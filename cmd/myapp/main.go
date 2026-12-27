package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // embed timezone data so APP_TIMEZONE works in any image

	"aumkeeper/api"
	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/aispend"
	"aumkeeper/internal/alerts"
	"aumkeeper/internal/assistant"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/aum/conversation"
	aummemory "aumkeeper/internal/aum/memory"
	"aumkeeper/internal/aumai"
	"aumkeeper/internal/billing"
	"aumkeeper/internal/config"
	"aumkeeper/internal/consent"
	"aumkeeper/internal/digest"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/growth"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/lifecycle"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupexpiry"
	"aumkeeper/internal/pickupmail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/rounds"
	"aumkeeper/internal/services"
	"aumkeeper/internal/success"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

func main() {

	log.Println("🔄 Starting AumKeeper server...")

	_ = godotenv.Load()

	// Error alerts go to ALERT_EMAILS (or ADMIN_EMAILS) through SMTP.
	alerter := alerts.New(mail.FromEnv(),
		alerts.Recipients(os.Getenv("ALERT_EMAILS"), os.Getenv("ADMIN_EMAILS")), alertAppName())
	if len(os.Args) > 1 && os.Args[1] == "alert-test" {
		// fly ssh console -C "/app/run-app alert-test"
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := alerter.SendTest(ctx); err != nil {
			log.Fatalf("❌ test alert: %v", err)
		}
		log.Println("✅ Test alert sent")
		return
	}
	if !alerter.Enabled() {
		log.Println("⚠️ Error alerts are log-only: set ALERT_EMAILS (or ADMIN_EMAILS) and SMTP_HOST")
	}
	// Ask Aum provider failures reach the same alert mail (#960).
	assistant.SetProviderHealth(assistant.NewProviderHealth(alerter,
		assistant.DefaultProviderErrorThreshold, assistant.DefaultProviderErrorWindow, nil))

	// --------------------------------------------------
	// Root context + graceful shutdown
	// --------------------------------------------------

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go handleSignals(cancel)

	// --------------------------------------------------
	// Templates
	// --------------------------------------------------

	templates := template.New("").Funcs(api.FuncMap())

	if _, err := templates.ParseGlob("api/templates/*.html"); err != nil {
		log.Fatalf("❌ template parse error: %v", err)
	}

	if _, err := templates.ParseGlob("api/templates/partials/*.html"); err != nil {
		log.Fatalf("❌ partial template parse error: %v", err)
	}

	log.Println("✅ Templates loaded successfully")

	// --------------------------------------------------
	// Renderer (FIXED)
	// --------------------------------------------------

	// Copy the templates for each currency before any of them runs (#1334).
	byCurrency, err := api.CurrencyTemplates(templates)
	if err != nil {
		log.Fatalf("❌ currency templates: %v", err)
	}
	renderer := render.NewRenderer(templates, false)
	for code, t := range byCurrency {
		renderer.AddCurrency(code, t)
	}

	// --------------------------------------------------
	// Routes + Database
	// --------------------------------------------------

	// The server starts at once with the no-database routes, so /healthz
	// answers and pages show "unavailable" messages even while Postgres is
	// down. When the database is reachable and migrated, the full routes
	// are swapped in. The app never exits because the database is down.
	app := &swapHandler{}
	app.set(buildRoutes(renderer, nil))

	// Shutdown waits for these to finish the email in hand (#1584).
	var emails workers

	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {
		// Staging must never reach production data (#612).
		if config.Staging() {
			if err := config.CheckStagingDatabase(dbURL); err != nil {
				log.Fatalf("❌ %v", err)
			}
		}

		// pgxpool.New does not connect yet; it only fails on a bad URL.
		poolCfg, err := db.PoolConfig(dbURL, os.Getenv)
		if err != nil {
			log.Fatalf("❌ DATABASE_URL / pool settings: %v", err)
		}
		pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
		if err != nil {
			log.Fatalf("❌ invalid DATABASE_URL: %v", err)
		}
		defer pool.Close()

		// AI spending caps (#905): every model client below is built with
		// this guard in front of it. A bad cap setting stops startup.
		spendCfg, err := aispend.ConfigFromEnv(os.Getenv)
		if err != nil {
			log.Fatalf("❌ AI spending settings: %v", err)
		}
		spendEnts := services.NewEntitlementService(repository.NewEntitlementRepository(repository.New(pool)))
		aiSpend = &aispend.Guard{Pool: pool, Config: spendCfg,
			Tier: func(ctx context.Context, ws domain.Workspace) (domain.Tier, error) {
				ent, err := spendEnts.For(ctx, ws)
				return ent.Tier, err
			}}

		go func() {
			err := retryUntil(ctx, "database", time.Second, 30*time.Second, func(ctx context.Context) error {
				pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := pool.Ping(pingCtx); err != nil {
					return fmt.Errorf("ping: %w", err)
				}
				if err := db.Migrate(ctx, pool); err != nil {
					return fmt.Errorf("migrate: %w", err)
				}
				return nil
			})
			if err != nil {
				return // shutting down
			}
			log.Println("✅ Postgres connected, schema up to date")
			app.set(buildRoutes(renderer, pool))
			log.Println("✅ Services initialized (DB mode)")
			// Objectives left unfinished by a restart or a crash, and
			// retries that have come due, are picked up by a worker that
			// asks the database once a minute and drives nothing while
			// every objective waits for a person or a later retry (#641).
			if e := aumEngine.Load(); e != nil {
				go e.Run(ctx, time.Minute)
				// The worker passes every minute; five minutes without
				// one is a stall worth an email (#960).
				stall := &alerts.Stall{
					Last: e.LastPass, MaxAge: 5 * time.Minute, Notifier: alerter,
					Key:     "aum-objective-worker-stalled",
					Summary: "Aum objective worker has stalled",
					Detail:  "The objective worker has not completed a pass for over 5 minutes, so Aum objectives are not being resumed or retried. Check the database connection and the app logs.",
				}
				go stall.Run(ctx, time.Minute)
				// Recurring objectives (#647): each due run is submitted
				// once through the same engine, in the business's time zone.
				sched := &aumtools.Scheduler{Engine: e, Store: aumtools.NewPGSchedules(pool, config.Location())}
				go sched.Run(ctx, time.Minute)
			}
			// Each finished, failed or waiting-for-approval session is
			// emailed to the person who started it once (#954).
			notices := &aumtools.NoticeMailer{Store: aumtools.NewPGNotices(pool), Mail: mail.FromEnv(), BaseURL: os.Getenv("BASE_URL")}
			emails.run(func() { notices.Run(ctx, 30*time.Second) })
			go services.RunOwnerRecommendations(ctx, repository.NewOwnerDecisionRepository(repository.New(pool)))
			// Saved Ask Aum conversations idle past their retention are
			// purged hourly (#903).
			go conversation.NewStore(pool).RunRetention(ctx, time.Hour, conversation.DefaultRetention)
			// So are memories past the last day their owner gave them (#1517).
			go aummemory.NewStore(pool).RunRetention(ctx, time.Hour)

			// Approved product files are added in the background (#627), one
			// machine per file.
			go newProductImports(pool).Run(ctx, 2*time.Second)

			// Automatic overdue invoice reminders for businesses that turn
			// them on (#64), checked hourly; each goes out once.
			reminders := newInvoiceMailer(pool, services.NewInvoiceService(
				repository.NewInvoiceRepository(repository.New(pool)), config.Location()))
			emails.run(func() { reminders.Run(ctx, 2*time.Minute, time.Hour) })

			// Daily digest of overdue tasks, low stock and overdue invoices
			// to owners and admins (#63): checked hourly, sent from 7am,
			// once per person per day.
			digests := &digest.Sender{
				Store:   repository.NewDigestStore(repository.New(pool)),
				Mail:    mail.FromEnv(),
				BaseURL: os.Getenv("BASE_URL"),
				Loc:     config.Location(),
			}
			emails.run(func() { digests.Run(ctx, 3*time.Minute, time.Hour) })

			// Routines (#1405): every minute, make the rounds that came due
			// and email managers about late critical ones. Safe on every
			// machine. ROUTINES_DISABLED=true turns it off.
			if os.Getenv("ROUTINES_DISABLED") != "true" {
				go (&rounds.Worker{
					Repo:   repository.NewRoutineRepository(repository.New(pool)),
					People: digests.Store, Mail: mail.FromEnv(), BaseURL: os.Getenv("BASE_URL"), Loc: config.Location(),
				}).Run(ctx, time.Minute)
			}

			// Trial reminder and follow-up emails (#205), checked hourly.
			// Every machine runs this; each email still goes out once.
			trials := &lifecycle.TrialMailer{
				Store:   repository.NewTrialEmailStore(repository.New(pool)),
				Mail:    mail.FromEnv(),
				BaseURL: os.Getenv("BASE_URL"),
				ReplyTo: api.SupportEmail(),
				// Offer a card only when card checkout is set up (#1151).
				CardPayments: cardCheckoutConfigured(),
				Loc:          config.Location(),
			}
			if !domain.EarlyAccess { // no trial ends during early access
				emails.run(func() { trials.Run(ctx, time.Minute, time.Hour) })
			}

			// Pickup order emails that couldn't go out at once (#529):
			// retried with backoff every minute. Safe on every machine.
			pickupMail := &pickupmail.Sender{DB: pool, Mail: mail.FromEnv(), BaseURL: os.Getenv("BASE_URL")}
			emails.run(func() { pickupMail.Run(ctx, 30*time.Second, time.Minute) })

			// AumKeeper's team hears that an owner sent their answers
			// (#1570); a failed email is tried again.
			team := os.Getenv("SALES_EMAIL")
			if team == "" {
				team, _, _ = strings.Cut(os.Getenv("ADMIN_EMAILS"), ",")
			}
			questionnaireMail := &handlers.QuestionnaireMailer{Pool: pool, Mail: mail.FromEnv(), To: strings.TrimSpace(team), BaseURL: os.Getenv("BASE_URL")}
			emails.run(func() { questionnaireMail.Run(ctx, 30*time.Second) })

			// Online pickup orders past the deadline in their store's rules
			// are cancelled and their stock returns (#527, #1556): not
			// accepted in time (48 hours unless the owner chose otherwise),
			// or not collected, if the owner chose that. Only orders placed
			// after the recorded go-live moment, capped per run, one machine
			// at a time. PICKUP_EXPIRY_DISABLED=true turns it off.
			if expiry := pickupexpiry.FromEnv(pool); expiry != nil {
				go expiry.Run(ctx, 2*time.Minute, 15*time.Minute)
			}

			// Aum AI (#1201): every minute, turn verified obstacles into
			// deduplicated incidents, checkpoint critical ones every two
			// minutes and verify when they clear. Reads only; one machine at
			// a time. AUM_AI_DISABLED=true turns it off.
			if aum := aumai.FromEnv(pool); aum != nil {
				go aum.Run(ctx, time.Minute, time.Minute)
			}

			// Custom domain ownership and certificates (#1055), when on.
			if checker := newDomainChecker(pool); checker != nil {
				go checker.Run(ctx, time.Minute)
			}
		}()

	} else {
		log.Println("⚠️ DATABASE_URL missing (running in local mode)")
	}

	if os.Getenv("BASE_URL") == "" && os.Getenv("APP_ENV") != "development" {
		log.Println("⚠️ BASE_URL not set: sign-up emails are disabled")
	}

	// --------------------------------------------------
	// Server
	// --------------------------------------------------

	port := getPort()

	server := &http.Server{
		Addr: ":" + port,
		// Outermost first: request ID, access log, error alerts, then
		// security headers, cross-site checks and size limits.
		Handler: httpsec.RequestID(httpsec.AccessLog(
			alerts.Middleware(alerter, secureHandler(app, os.Getenv("APP_ENV") == "development")))),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("🌐 Server running on :%s", port)

		if err := server.ListenAndServe(); err != nil &&
			err != http.ErrServerClosed {

			log.Printf("❌ server error: %v", err)
			cancel()
		}
	}()

	<-ctx.Done()

	gracefulShutdown(server, requestDrain)
	emails.wait(emailDrain)
}

// --------------------------------------------------
// Helpers
// --------------------------------------------------

// alertAppName labels alert emails with the site's host.
func alertAppName() string {
	if u := os.Getenv("BASE_URL"); u != "" {
		u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
		return strings.TrimSuffix(u, "/")
	}
	return "AumKeeper"
}

func getPort() string {
	if p := os.Getenv("PORT"); p != "" {
		return p
	}
	return "8080"
}

func handleSignals(cancel context.CancelFunc) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT, syscall.SIGTERM)
	<-c
	cancel()
}

func gracefulShutdown(server *http.Server, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Printf("❌ shutdown error: %v", err)
		return
	}

	log.Println("✅ Server gracefully stopped")
}

// secureHandler adds site-wide security headers, blocks cross-site form
// posts (CSRF) and caps request sizes (1 MB forms, 110 MB uploads). The Stripe webhook is called by Stripe's servers, not
// a browser page, and checks Stripe's signature instead.
func secureHandler(next http.Handler, devMode bool) http.Handler {
	exempt := func(r *http.Request) bool { return r.URL.Path == "/stripe/webhook" }
	return httpsec.Headers(httpsec.SameOrigin(httpsec.BodyLimit(next), exempt), httpsec.HeaderOptions{HSTS: !devMode})
}

func cacheControlMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
		next.ServeHTTP(w, r)
	})
}

// buildRoutes wires services, handlers and routes. pool may be nil: every
// page then renders its "unavailable" state and writes return 503.
func buildRoutes(renderer *render.Renderer, pool *pgxpool.Pool) http.Handler {
	return buildRoutesWithMailer(renderer, pool, mail.FromEnv())
}

// aumEngine is the objective engine of the routes built last. main starts
// its worker; tests that build routes never do.
var aumEngine atomic.Pointer[aumtools.Engine]

// routeMux is a ServeMux that remembers what was registered, so a test can
// try every route as every role (#1537).
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func newRouteMux() *routeMux { return &routeMux{ServeMux: http.NewServeMux()} }

func (m *routeMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}

func (m *routeMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(h))
}

// appRoutes is the app's and the store pages' routes as built last. Only
// tests read it.
var appRoutes atomic.Pointer[[]*routeMux]

func buildRoutesWithMailer(renderer *render.Renderer, pool *pgxpool.Pool, mailer mail.Mailer) http.Handler {
	var staffService *services.StaffService
	var timeClockService *services.TimeClockService
	var onboardingService *services.OnboardingService
	var twoFactorService *services.TwoFactorService
	var teamService *services.TeamService
	var ownerClaims *services.OwnerClaimService
	var customerService *services.CustomerService
	var billingService *services.BillingService
	var feedbackService *services.FeedbackService
	var adminService *services.AdminService
	var dashboardService *services.DashboardService
	var taskService *services.TaskService
	var productService *services.ProductService
	var catalogService *services.CatalogService
	var orderService *services.OrderService
	var invoiceService *services.InvoiceService
	var reportService *services.ReportService
	var ledgerService *services.LedgerService
	var payrollService *services.PayrollService
	var performanceService *services.PerformanceService
	var myDayService *services.MyDayService
	// Rate-limit counts shared by every app machine; nil without a database.
	var rateStore handlers.RateLimitStore

	if pool != nil {
		repos := repository.New(pool)
		rateStore = repository.NewRateLimitStore(repos)
		staffRepo := repository.NewStaffRepository(repos)
		staffService = services.NewStaffService(staffRepo)
		customerService = services.NewCustomerService(repository.NewCustomerRepository(repos))
		productService = services.NewProductService(repository.NewProductRepository(repos))
		orderService = services.NewOrderService(repository.NewOrderRepository(repos), config.Location())
		invoiceService = services.NewInvoiceService(repository.NewInvoiceRepository(repos), config.Location())
		reportService = services.NewReportService(repository.NewReportRepository(repos), config.Location())
		ledgerService = services.NewLedgerService(repository.NewLedgerRepository(repos), config.Location())
		payrollService = services.NewPayrollService(repository.NewPayrollRepository(repos), repository.NewTimeEntryRepository(repos), config.Location())
		timeClockService = services.NewTimeClockService(
			staffRepo,
			repository.NewTimeEntryRepository(repos),
		)
		taskService = services.NewTaskService(repository.NewTaskRepository(repos)).WithMedia(repository.NewTaskMediaRepository(repos))
		myDayService = services.NewMyDayService(repository.NewMyDayRepository(repos), taskService, timeClockService, config.Location())
		performanceService = services.NewPerformanceService(
			repository.NewPerformanceRepository(repos), staffRepo, taskService, config.Location(),
		)
		dashboardService = services.NewDashboardService(
			repository.NewDashboardRepository(repos),
			timeClockService,
			config.Location(),
		)
		onboardingService = services.NewOnboardingService(
			repository.NewAccountRepository(repos),
			mailer,
		)
		twoFactorService = services.NewTwoFactorService(repository.NewTwoFactorRepository(repos))
		billingService = newBillingService(repos).WithMailer(mailer)
		// One list (ADMIN_EMAILS) decides who is AumKeeper staff, on the
		// account and on every staff page.
		onboardingService.WithPlatformAdmins(billingService.IsAdmin)
		adminService = services.NewAdminService(repository.NewAdminRepository(repos), config.Location())
		feedbackInbox := os.Getenv("FEEDBACK_EMAIL")
		if feedbackInbox == "" {
			feedbackInbox = os.Getenv("SALES_EMAIL")
		}
		feedbackService = services.NewFeedbackService(repository.NewFeedbackRepository(repos), mailer,
			feedbackInbox, strings.Split(os.Getenv("ADMIN_EMAILS"), ","), os.Getenv("BASE_URL"))
		catalogService = services.NewCatalogService(repository.NewProductRepository(repos), customerService, mailer, config.Location())
		// Shared by every app machine, like the other limits (#607).
		catalogService.Limit = handlers.NewRateLimiter(services.CatalogEmailsPerHour, time.Hour).WithStore(rateStore, "catalog-email")
		ownerClaims = services.NewOwnerClaimService(pool, onboardingService, mailer)
		teamService = services.NewTeamService(
			repository.NewTeamRepository(repos),
			onboardingService,
			mailer,
		)
	}

	offerCountries(os.Getenv("OFFER_COUNTRIES"))
	baseURL := os.Getenv("BASE_URL")
	devMode := os.Getenv("APP_ENV") == "development"
	shopHosts := newStorefrontHosts(baseURL, os.Getenv("STOREFRONT_BASE_DOMAIN"), devMode)
	if customDomainsEnabled() && pool != nil {
		// Shop owners' own domains (#1056): only active, verified hosts.
		shopHosts = shopHosts.withCustomHosts(entitledHostLookup(repository.NewStorefrontDomains(pool), customDomainPlans(pool).AllowsCustomDomain))
	}
	onboardingHandler := handlers.NewOnboardingHandler(renderer, onboardingService, baseURL, devMode)
	onboardingHandler.SignInLimit.WithStore(rateStore, "signin")
	onboardingHandler.TwoFactor = twoFactorService
	if orderService != nil {
		onboardingHandler.TaxRates = orderService
	}
	if pool != nil {
		onboardingHandler.BusinessSetup = true
		// New owners answer one question, then go online from a photo (#1204).
		onboardingHandler.GoOnline = handlers.GoOnlinePhotoPath
		onboardingHandler.NoteEntry = func(ctx context.Context, email, entry string) {
			if err := growth.RecordSignupEntry(ctx, pool, email, entry); err != nil {
				log.Print("growth sign-up entry unavailable")
			}
		}
	}
	teamHandler := handlers.NewTeamHandler(renderer, teamService, baseURL, devMode)

	mux, shopMux := newRouteMux(), newRouteMux()
	appRoutes.Store(&[]*routeMux{mux, shopMux})

	// Static files
	static := http.StripPrefix(
		"/static/",
		http.FileServer(http.Dir("api/static")),
	)
	static = cacheControlMiddleware(static)
	mux.Handle("/static/", static)
	// Checkout and merchant status must agree on whether orders can be signed.
	checkoutKey := []byte(os.Getenv("CHECKOUT_SIGNING_KEY"))
	ordersEnabled := os.Getenv("STOREFRONT_ORDERS_ENABLED") == "true" && len(checkoutKey) >= 32
	handlers.SetStoreAppOrigin(baseURL)
	// Any shop path the routes below don't serve gets the branded 404.
	shopMux.HandleFunc("GET /", handlers.StorefrontNotFound)
	shopMux.Handle("GET "+storefrontStylesheet, static)
	shopMux.Handle("GET "+storefrontTokens, static)

	// Health check: the process is up. It does not depend on the database,
	// so a database outage does not make Fly restart the app.
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	// Readiness for an outside uptime monitor: the app is up AND can reach
	// Postgres. Not used by Fly, so a database outage alerts without
	// restarting machines.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if pool == nil {
			http.Error(w, "database not connected", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})

	// Routes
	mux.Handle("/", handlers.NewHomeHandler(renderer).WithSessions(onboardingService))
	mux.Handle("GET /features/{module}", handlers.NewFeaturesHandler(renderer))
	mux.HandleFunc("GET /for", func(w http.ResponseWriter, r *http.Request) {
		renderer.OK(w, "audiences", &render.RenderData{
			Title:       "Who AumKeeper is for · AumKeeper",
			Description: "Explore AumKeeper for independent businesses, founders, students, staff, and business educators.",
			Page:        "audiences",
		})
	})
	mux.Handle("GET /for/{slug}", handlers.NewIndustriesHandler(renderer))
	mux.Handle("POST /for/{slug}/workflow-click/{action}", handlers.NewIndustryWorkflowClicks(func(ctx context.Context, slug, action string) {
		if pool == nil {
			return
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO public_industry_workflow_counts (day, industry, action)
			VALUES ((NOW() AT TIME ZONE 'UTC')::date, $1, $2)
			ON CONFLICT (day, industry, action) DO UPDATE
			SET clicks = public_industry_workflow_counts.clicks + 1`, slug, action)
		if err != nil {
			log.Print("industry workflow click counter unavailable")
		}
	}))
	journeyLimit := handlers.NewRateLimiter(60, time.Minute) // in memory on purpose: a shared store would persist client IPs
	mux.Handle("POST /growth/event", httpsec.RateLimit(journeyLimit, time.Minute, handlers.NewJourneyEvents(func(ctx context.Context, path string, ev growth.Event) {
		if pool == nil {
			return
		}
		if err := growth.Record(ctx, pool, time.Now(), path, ev); err != nil {
			log.Print("growth journey counter unavailable")
		}
	})))
	mux.HandleFunc("GET /demo", func(w http.ResponseWriter, r *http.Request) {
		renderer.OK(w, "sale-demo", &render.RenderData{
			Title:       "Try a sample sale · AumKeeper",
			Description: "Try a sample cash sale, see stock update, and view a receipt without signing up.",
			Page:        "sale-demo",
		})
	})
	mux.Handle("GET /demo/store", handlers.NewSampleStorefrontHandler())
	direct := handlers.NewFounderDirect(renderer, baseURL, rateStore)
	mux.Handle("GET /founder-direct", direct)
	mux.Handle("POST /founder-direct", direct)
	help := handlers.NewHelpHandler(renderer)
	help.FounderDirectAvailable = direct != nil
	mux.Handle("GET /help", help)
	mux.HandleFunc("GET /connect", func(w http.ResponseWriter, r *http.Request) {
		renderer.OK(w, "connect", &render.RenderData{
			Title:                  "AumKeeper Connect",
			Description:            "Try AumKeeper, set up your business on any device and get help from anywhere.",
			Page:                   "connect",
			FounderDirectAvailable: direct != nil,
		})
	})
	mux.Handle("GET /about", handlers.NewAboutHandler(renderer))
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\nDisallow: /dashboard\nDisallow: /auth/\nDisallow: /apply/\nSitemap: https://aumkeeper.com/sitemap.xml\n"))
	})
	mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://aumkeeper.com/</loc></url>
  <url><loc>https://aumkeeper.com/for</loc></url>
  <url><loc>https://aumkeeper.com/demo</loc></url>
  <url><loc>https://aumkeeper.com/connect</loc></url>
  <url><loc>https://aumkeeper.com/about</loc></url>
  <url><loc>https://aumkeeper.com/features/orders</loc></url>
  <url><loc>https://aumkeeper.com/features/products</loc></url>
  <url><loc>https://aumkeeper.com/features/customers</loc></url>
  <url><loc>https://aumkeeper.com/features/staff</loc></url>
  <url><loc>https://aumkeeper.com/tools/profit-margin-calculator</loc></url>
  <url><loc>https://aumkeeper.com/tools/business-plan-generator</loc></url>
  <url><loc>https://aumkeeper.com/tools/plan-profit-calculator</loc></url>
` + industrySitemap() + `</urlset>
`))
	})
	businessPlan := handlers.NewBusinessPlanHandler(renderer, func(ctx context.Context) {
		if pool == nil {
			return
		}
		_, err := pool.Exec(ctx, `INSERT INTO public_growth_daily_counts (day, plans_generated) VALUES ((NOW() AT TIME ZONE 'UTC')::date, 1) ON CONFLICT (day) DO UPDATE SET plans_generated = public_growth_daily_counts.plans_generated + 1`)
		if err != nil {
			log.Print("growth plan counter unavailable")
		}
	})
	mux.Handle("POST /plan-tasks/handoff", handlers.PlanHandoffHandler())
	mux.Handle("GET /tools/business-plan-generator", businessPlan)
	mux.Handle("POST /tools/business-plan-generator", businessPlan)
	profitMargin := handlers.NewProfitMarginHandler(renderer)
	mux.Handle("GET /tools/profit-margin-calculator", profitMargin)
	mux.Handle("POST /tools/profit-margin-calculator", profitMargin)
	// Plan profitability calculator (#625).
	planProfit := handlers.NewPlanProfitHandler(renderer)
	mux.Handle("GET /tools/plan-profit-calculator", planProfit)
	mux.Handle("POST /tools/plan-profit-calculator", planProfit)
	// Add to home screen (#65): the app manifest and service worker.
	mux.HandleFunc("GET /manifest.webmanifest", handlers.Manifest)
	mux.HandleFunc("GET /sw.js", handlers.ServiceWorker)
	if pool != nil {
		// One-click withdrawal of promotional consent (#812).
		mux.Handle("GET /unsubscribe/{token}", handlers.NewUnsubscribeHandler(&consent.Store{DB: pool}))
		mux.Handle("POST /unsubscribe/{token}", handlers.NewUnsubscribeHandler(&consent.Store{DB: pool}))
		// The public shop takes anonymous traffic, so each visitor (by IP)
		// gets a generous browsing allowance and a tighter one for changing
		// the cart and pricing checkout.
		shopBrowse := handlers.NewRateLimiter(120, time.Minute).WithStore(rateStore, "shop-browse")
		shopWrite := handlers.NewRateLimiter(30, time.Minute).WithStore(rateStore, "shop-write")
		browse := func(h http.Handler) http.Handler { return httpsec.RateLimit(shopBrowse, time.Minute, h) }
		write := func(h http.Handler) http.Handler { return httpsec.RateLimit(shopWrite, time.Minute, h) }
		// The store's own signed-in owner also sees "Edit my website" (#1223).
		var ownerCheck handlers.StoreOwnerCheck
		if onboardingService != nil {
			ownerCheck = storeOwnerCheck(onboardingService)
		}
		// Edit Mode on the owner's own store (#1225) waits for AUM_DIRECT=on.
		handlers.DirectEdit = handlers.DirectEditEnabled()
		shopMux.Handle("GET /shop/{slug}", browse(handlers.NewPublicStorefrontHandler(pool, ordersEnabled, ownerCheck)))
		// A product's own page, the link owners share (#1192 WP03).
		shopMux.Handle("GET /shop/{slug}/p/{id}", browse(handlers.NewPublicProductHandler(pool, ordersEnabled)))
		// The age check at a store's door (#1166): the visitor's own answer.
		shopMux.Handle("POST /shop/{slug}/age", write(handlers.NewStoreAgeConfirmHandler(pool)))
		// One catalog page asks for up to 100 pictures, so they have their
		// own, larger allowance.
		shopPhotos := handlers.NewRateLimiter(600, time.Minute).WithStore(rateStore, "shop-photos")
		shopMux.Handle("GET /shop/{slug}/photo/{id}", httpsec.RateLimit(shopPhotos, time.Minute, handlers.NewPublicPhotoHandler(pool)))
		shopMux.Handle("GET /shop/{slug}/branding/{kind}", httpsec.RateLimit(shopPhotos, time.Minute, handlers.NewPublicStorefrontBrandHandler(pool)))
		shopMux.Handle("POST /shop/{slug}/cart", write(handlers.NewCartHandler(pool, ordersEnabled)))
		shopMux.Handle("GET /shop/{slug}/cart", browse(handlers.NewCartHandler(pool, ordersEnabled)))
		// Aum in the store (#1746): finds products and changes the cart in
		// the visitor's words. No AI model; its own allowance.
		shopAum := handlers.NewRateLimiter(30, time.Minute).WithStore(rateStore, "shop-aum")
		shopMux.Handle("POST /shop/{slug}/aum", httpsec.RateLimit(shopAum, time.Minute, handlers.NewShopAumHandler(pool, ordersEnabled)))
		shopMux.Handle("GET /shop/{slug}/cart/checkout", write(handlers.NewGuestCheckoutHandlerWithOrders(pool, ordersEnabled, checkoutKey)))
		// Without the flag the checkout stays read-only: POST is not registered,
		// so the mux answers 405 as it did before orders existed.
		if ordersEnabled {
			shopMux.Handle("POST /shop/{slug}/cart/checkout", write(handlers.NewGuestSubmitHandler(pool, checkoutKey, ordersEnabled, mailer, baseURL)))
		}
		// Quote requests for services (#1192 WP06): no cart or pickup. The
		// form is shown read-only when orders are off; POST needs them on.
		inquiry := handlers.NewServiceInquiryHandlerWithAlerts(pool, checkoutKey, ordersEnabled, mailer, baseURL)
		shopMux.Handle("GET /shop/{slug}/ask", browse(inquiry))
		if ordersEnabled {
			shopMux.Handle("POST /shop/{slug}/ask", write(inquiry))
		}
		// A guest's private order status page and link recovery (#526).
		// Recovery sends email, so it also has a per-address allowance.
		shopMux.Handle("GET /shop/{slug}/order", browse(handlers.NewPickupStatusHandler(pool, config.Location())))
		recoverPerAddress := handlers.NewRateLimiter(3, time.Hour).WithStore(rateStore, "shop-order-recover")
		shopMux.Handle("POST /shop/{slug}/order/recover", write(handlers.NewPickupRecoverHandler(pool, mailer, baseURL, recoverPerAddress)))
	} else {
		shopMux.HandleFunc("GET /shop/{slug}", dbUnavailable)
	}
	// App pages need a signed-in user with a workspace (in DB mode). Saving
	// works on every plan, Free included (#730); paid features are checked
	// separately with handlers.RequireFeature.
	// The Go Online flow (#1204); nil without a database.
	var goOnline *handlers.GoOnlineHandler
	protectAPI := func(h http.Handler) http.Handler {
		return handlers.RequireWorkspace(onboardingService, handlers.RequireWritable(h))
	}
	// App pages also read the workspace's entitlement once, so they offer
	// Aum drafting only where the server will allow it (#761). Not for the
	// JSON routes below, which check the entitlement themselves.
	var pageEnts handlers.Entitlements
	if pool != nil {
		pageEnts = services.NewEntitlementService(repository.NewEntitlementRepository(repository.New(pool)))
	}
	protectWith := func(offered func() bool) func(http.Handler) http.Handler {
		return func(h http.Handler) http.Handler {
			return handlers.RequireWorkspace(onboardingService,
				handlers.WithEntitlement(pageEnts, offered, handlers.RequireWritable(h)))
		}
	}
	protect := protectWith(render.AumDrafting)
	// pages is protect without the read-only check, for pages that stay
	// open when saving is blocked (data, billing, admin).
	pages := func(h http.Handler) http.Handler {
		return handlers.RequireWorkspace(onboardingService, handlers.WithEntitlement(pageEnts, render.AumDrafting, h))
	}
	// staffPages is pages for AumKeeper's own staff pages (/admin and
	// below): a platform admin with no business of their own gets in too,
	// so an administrator account needs no business (#889). Each handler
	// still checks ADMIN_EMAILS itself and answers 404 to everyone else.
	staffPages := func(h http.Handler) http.Handler {
		return handlers.RequireWorkspaceOrPlatformAdmin(onboardingService, handlers.WithEntitlement(pageEnts, render.AumDrafting, h))
	}
	// The command assistant (#565, #570) is on when a Claude API key is set
	// (#901: a key of only spaces counts as unset).
	aumCfg, aumWarnings := config.AssistantFromEnv(os.Getenv)
	for _, w := range aumWarnings {
		log.Println("⚠️", w)
	}
	assistantOn := pool != nil && aumCfg.Enabled()
	dashboard := handlers.NewDashboardHandler(renderer).WithService(dashboardService)
	dashboard.Assistant = assistantOn
	if pool != nil {
		dashboard.Decisions = repository.NewOwnerDecisionRepository(repository.New(pool))
		dashboard.PickupAlerts = true
		dashboard.Storefront = pool
		tours := repository.NewFirstSaleTourRepository(pool)
		dashboard.Tours = tours
		tourHandler := protect(&handlers.FirstSaleTourHandler{Tours: tours})
		for _, p := range []string{handlers.TourSkipPath, handlers.TourResumePath, handlers.TourReportPath} {
			mux.Handle("POST "+p, tourHandler)
		}
		mux.Handle("GET /dashboard/pickup-alert", protect(handlers.NewPickupAlertHandler(pool)))
	}
	dashboardHandler := protect(dashboard)
	mux.Handle("/dashboard", dashboardHandler)
	// Consented task timing for Operation Aum Direct (#1224): signed-in
	// people only, and nothing is stored without a session started on
	// /measure. pages, not protect: a read-only business can still be timed.
	// Off unless TASK_TIMING=on (staging), so production owners never see it.
	taskTiming := handlers.NewTaskTimingHandler(api.TaskTimingEnabled(), func(ctx context.Context, run growth.TaskRun) error {
		if pool == nil {
			return fmt.Errorf("task timing: no database")
		}
		return growth.RecordTaskRun(ctx, pool, time.Now(), run)
	})
	taskTimingLimit := handlers.NewRateLimiter(120, time.Minute)
	mux.Handle("GET /measure", pages(http.HandlerFunc(taskTiming.Page)))
	mux.Handle("POST /measure/start", pages(http.HandlerFunc(taskTiming.Start)))
	mux.Handle("POST /measure/stop", pages(http.HandlerFunc(taskTiming.Stop)))
	mux.Handle("POST /measure/record", httpsec.RateLimit(taskTimingLimit, time.Minute, pages(http.HandlerFunc(taskTiming.RecordRun))))
	// Aum drafts field values on workspace pages (#604): on whenever a
	// Claude key is set, unless AUM_GUIDE=off. It reaches the model, so it
	// is part of Intelligent like the rest of Aum (#730, #761): a signed-in
	// workspace and the Aum entitlement are checked on the server before
	// the limits and the model. Without a database there is no workspace
	// or plan to check, so the route is not mounted at all.
	if render.AumDrafting() && pool != nil {
		guideEnts := services.NewEntitlementService(repository.NewEntitlementRepository(repository.New(pool)))
		limit := handlers.NewRateLimiter(5, time.Minute).WithStore(rateStore, "guide-minute")
		budget := handlers.NewRateLimiter(500, 24*time.Hour).WithStore(rateStore, "guide-day")
		perBusiness := handlers.NewRateLimiter(handlers.GuideBusinessDailyLimit, 24*time.Hour).WithStore(rateStore, "guide-day-ws")
		// Signed-in questions are answered from the business's own memory,
		// products and (owners and admins) recent sales, with sources (#902).
		grounder := &handlers.GuideGrounder{Memory: aummemory.NewStore(pool)}
		if productService != nil {
			grounder.Products = productService
		}
		if p, ok := repository.NewDashboardRepository(repository.New(pool)).(assistant.ProfitReader); ok {
			grounder.Profits = p
		}
		guide := httpsec.RateLimit(limit, time.Minute, handlers.GuideHandlerWithGrounding(newGuideModel(), budget, perBusiness, grounder))
		mux.Handle("POST /assistant/guide", protectAPI(handlers.RequireFeature(guideEnts, domain.FeatureAum, guide)))
	}
	practice := http.HandlerFunc(handlers.AskPractice)
	mux.Handle("GET /assistant/practice/", protect(practice))
	scans := handlers.NewRateLimiter(6, time.Minute).WithStore(rateStore, "practice-scan")
	mux.Handle("POST /assistant/practice/scan", protect(httpsec.RateLimit(scans, time.Minute, practice)))
	mux.Handle("POST "+handlers.DismissFirstRunPath, dashboardHandler)
	mux.Handle("POST "+handlers.DashboardLifecyclePath, dashboardHandler)
	if pool != nil {
		mux.Handle("POST /owner-decisions/{id}", protect(handlers.NewOwnerDecisionHandler(repository.NewOwnerDecisionRepository(repository.New(pool)))))
		// The owner's recommendations and brief (#1467). pages, not
		// protect: a read-only business can still read them.
		ownerAdvice := pages(handlers.NewAdviceHandler(renderer, repository.NewAdviceRepository(pool)))
		mux.Handle("GET "+handlers.AdvicePath, ownerAdvice)
		mux.Handle("GET "+handlers.BriefPath, ownerAdvice)
		mux.Handle("POST "+handlers.AdvicePath, protect(handlers.NewAdviceHandler(renderer, repository.NewAdviceRepository(pool))))
		reviewBusiness := protect(handlers.NewOwnerActivationHandler(pool))
		mux.Handle("GET /review-business", reviewBusiness)
		mux.Handle("POST /review-business/prices", reviewBusiness)
		mux.Handle("POST /review-business/activate", reviewBusiness)
		dashboard.ReviewNeeded = func(ctx context.Context, ws int) bool { return repository.ReviewNeeded(ctx, pool, ws) }
		supportAccess := protect(handlers.NewSupportAccessHandler(pool))
		mux.Handle("GET /support-access", supportAccess)
		mux.Handle("POST /support-access/grant", supportAccess)
		mux.Handle("POST /support-access/revoke", supportAccess)
		merchantStore := protect(handlers.NewMerchantStoreHandler(pool, shopHosts.shopDomain, ordersEnabled))
		mux.Handle("GET /online-store", merchantStore)
		mux.Handle("POST /online-store", merchantStore)
		businessSetup := protect(handlers.NewBusinessSetupHandler(pool))
		mux.Handle("GET "+handlers.BusinessSetupPath, businessSetup)
		mux.Handle("POST "+handlers.BusinessSetupPath, businessSetup)
		// Go Online (#1204): photo, review, live. Aum drafts the details when
		// it is on (goOnline.Draft is set with the executor below).
		goOnline = &handlers.GoOnlineHandler{DB: pool, Products: productService, Ordering: ordersEnabled,
			ShopLink: handlers.StorefrontLink(pool, shopHosts.shopDomain, baseURL)}
		goOnlinePage := protect(goOnline)
		goOnlinePhotos := handlers.NewRateLimiter(10, time.Minute).WithStore(rateStore, "go-online")
		mux.Handle("GET "+handlers.GoOnlinePhotoPath, goOnlinePage)
		mux.Handle("POST "+handlers.GoOnlinePhotoPath, protect(handlers.LimitPhotos(goOnlinePhotos, handlers.WithIdempotencyKey(goOnline))))
		mux.Handle("GET "+handlers.GoOnlineReviewPath, goOnlinePage)
		mux.Handle("POST "+handlers.GoOnlineReviewPath, goOnlinePage)
		mux.Handle("GET "+handlers.GoOnlineLivePath, goOnlinePage)
		publishing := protect(handlers.NewPublishingHandler(pool))
		// The owner's own read-only preview, also while the store is hidden (#391).
		preview := protect(handlers.NewStorefrontPreviewHandler(pool, ordersEnabled))
		mux.Handle("GET /online-store/preview", preview)
		mux.Handle("GET /online-store/preview/photo/{id}", preview)
		branding := protect(handlers.NewMerchantStorefrontBrandHandler(pool))
		mux.Handle("GET /online-store/preview/branding/{kind}", branding)
		mux.Handle("POST /online-store/branding/{kind}", branding)
		mux.Handle("GET /online-store/products", publishing)
		mux.Handle("POST /online-store/products", publishing)
		inquiries := protect(handlers.NewServiceInquiriesHandler(pool, config.Location()))
		mux.Handle("GET /online-store/inquiries", inquiries)
		mux.Handle("POST /online-store/inquiries", inquiries)
		// Your domain (#1057). Off, the page shows the coming-soon notice.
		domainSettings := protect(handlers.NewDomainSettingsHandler(handlers.DomainSettings{
			Enabled:      customDomainsEnabled(),
			Store:        newDomainStore(pool),
			Ents:         pageEnts,
			ShopLink:     handlers.StorefrontLink(pool, shopHosts.shopDomain, baseURL),
			Reserved:     []string{shopHosts.app, shopHosts.shopDomain},
			CNAMETarget:  os.Getenv("CUSTOM_DOMAIN_CNAME_TARGET"),
			IPv4:         os.Getenv("CUSTOM_DOMAIN_IPV4"),
			IPv6:         os.Getenv("CUSTOM_DOMAIN_IPV6"),
			SupportEmail: api.SupportEmail(),
		}))
		mux.Handle("GET "+handlers.DomainSettingsPath, domainSettings)
		mux.Handle("POST "+handlers.DomainSettingsPath, domainSettings)
		// Store Studio: design draft, publish, history, rollback (#932, #934).
		studio := protect(handlers.NewStoreStudioHandler(pool))
		mux.Handle("GET /online-store/design", studio)
		mux.Handle("POST /online-store/design", studio)
		// The draft hero picture (#925).
		heroImage := protect(handlers.NewStoreStudioHeroImageHandler(pool))
		mux.Handle("GET /online-store/design/hero-image", heroImage)
		mux.Handle("POST /online-store/design/hero-image", heroImage)
	} else {
		mux.HandleFunc("GET /online-store", dbUnavailable)
		mux.HandleFunc("POST /online-store", dbUnavailable)
		mux.HandleFunc("GET /online-store/products", dbUnavailable)
		mux.HandleFunc("GET /online-store/preview", dbUnavailable)
		mux.HandleFunc("POST /online-store/products", dbUnavailable)
	}
	staffsHandler := handlers.NewStaffsHandler(renderer, staffService).WithTasks(taskService, config.Location()).WithClock(timeClockService)
	if pool != nil {
		// Job applications (#467): a public form behind the business's own
		// link, and the applicants in the Staff section.
		applyBrowse := handlers.NewRateLimiter(60, time.Minute).WithStore(rateStore, "apply-browse")
		applyWrite := handlers.NewRateLimiter(10, time.Minute).WithStore(rateStore, "apply-write")
		apply := handlers.NewApplyHandler(pool)
		mux.Handle("GET /apply/{code}", httpsec.RateLimit(applyBrowse, time.Minute, apply))
		mux.Handle("POST /apply/{code}", httpsec.RateLimit(applyWrite, time.Minute, apply))
		applicants := protect(handlers.NewApplicantsHandler(renderer, pool, staffService, baseURL, config.Location()))
		mux.Handle("GET /applicants", applicants)
		mux.Handle("POST /applicants/link", applicants)
		mux.Handle("POST /applicants/{id}", applicants)
		staffsHandler.WithApplicants(func(ctx context.Context, workspaceID int) (int, error) {
			counts, err := repository.CountJobApplications(ctx, pool, workspaceID)
			return counts["new"], err
		})
	}
	mux.Handle("/staffs", protect(staffsHandler))
	mux.Handle("/timeclock", protect(handlers.NewTimeClockHandler(renderer, timeClockService)))
	var checklistService *services.ChecklistService
	if pool != nil {
		checklistService = services.NewChecklistService(repository.NewChecklistRepository(repository.New(pool)), config.Location())
	}
	// Store login: staff sign in with a PIN on a shared store device.
	var storeService *services.StoreService
	if pool != nil {
		storeService = services.NewStoreService(repository.NewStoreRepository(repository.New(pool)), storePINKey(devMode))
	}
	secure := handlers.SecureCookies(baseURL, devMode)
	storeHandler := handlers.NewStoreHandler(renderer, storeService, onboardingService, secure, config.Location())
	storeSignIn := handlers.NewRateLimiter(20, time.Minute).WithStore(rateStore, "store-signin")
	mux.Handle("GET /store", storeHandler)
	mux.Handle("POST /store/signin", httpsec.RateLimit(storeSignIn, time.Minute, storeHandler))
	mux.Handle("POST /store/signout", storeHandler)
	mux.Handle("GET /store/pin", storeHandler)
	mux.Handle("POST /store/pin", httpsec.RateLimit(storeSignIn, time.Minute, storeHandler))
	if storeService != nil {
		storeSetup := protect(handlers.StoreSetupHandler{StoreHandler: storeHandler})
		mux.Handle("GET /store/setup", storeSetup)
		mux.Handle("POST /store/setup", storeSetup)
		mux.Handle("POST /store/devices/{id}/remove", storeSetup)
		mux.Handle("POST /store/pins/{staff}", storeSetup)
	}
	checklistsHandler := protect(handlers.NewChecklistsHandler(renderer, checklistService))
	mux.Handle("/checklists", checklistsHandler)
	mux.Handle("POST /checklists/tick", checklistsHandler)
	mux.Handle("POST /checklists/{id}/archive", checklistsHandler)
	handoffsHandler := protect(handlers.NewHandoffsHandler(checklistService))
	mux.Handle("POST /checklists/handoff", handoffsHandler)
	mux.Handle("POST /handoffs/{id}/resolve", handoffsHandler)
	// Routines: work that comes back by time, shift or event (#1405).
	var routineService *services.RoutineService
	if pool != nil {
		routineService = services.NewRoutineService(repository.NewRoutineRepository(repository.New(pool)), taskService, config.Location())
	}
	var scheduleService *services.ScheduleService
	if pool != nil {
		scheduleService = services.NewScheduleService(repository.NewShiftRepository(repository.New(pool)), repository.NewPayrollRepository(repository.New(pool)))
		// A published week is checked against the routines (#1429).
		scheduleHandler := protect(handlers.NewScheduleHandler(renderer, scheduleService, staffService, config.Location()).WithRoutines(routineService))
		mux.Handle("GET /schedule", scheduleHandler)
		mux.Handle("POST /schedule/shifts", scheduleHandler)
		mux.Handle("GET /schedule/shifts/{id}/edit", scheduleHandler)
		mux.Handle("POST /schedule/shifts/{id}/edit", scheduleHandler)
		mux.Handle("POST /schedule/shifts/{id}/delete", scheduleHandler)
		mux.Handle("POST /schedule/publish", scheduleHandler)
		mux.Handle("POST /schedule/copy", scheduleHandler)
		mux.Handle("POST /schedule/repeat", scheduleHandler)
		mux.Handle("POST /schedule/repeat/{batch}/undo", scheduleHandler)
	}
	routinesHandler := handlers.NewRoutinesHandler(renderer, routineService, staffService, config.Location())
	if pool != nil && reportService != nil {
		routinesHandler.WithResults(services.NewResultsService(repository.NewRoutineRepository(repository.New(pool)), reportService, config.Location()))
	}
	registerRoutines(mux, protect(routinesHandler))
	// Whether a published week's crew can do the routines, and better
	// times for recommended work, applied with one tap (#1429).
	routineFit := protect(handlers.NewRoutineFitHandler(renderer, routineService, config.Location()))
	for _, p := range []string{"GET /routines/fit", "POST /routines/fit/apply", "POST /routines/fit/undo/{batch}"} {
		mux.Handle(p, routineFit)
	}
	myDayHandler := protect(handlers.NewMyDayHandler(renderer, myDayService, taskService, config.Location()).WithChecklists(checklistService).WithSchedule(scheduleService).WithRoutines(routineService))
	mux.Handle("/myday", myDayHandler)
	mux.Handle("/myday/", myDayHandler)
	mux.Handle("/timesheet", protect(handlers.NewTimesheetHandler(renderer, timeClockService, config.Location())))
	if pool != nil && timeClockService != nil {
		// Owners and admins review and correct punches before payroll (#428).
		shiftReview := protect(handlers.NewShiftReviewHandler(renderer, pool, timeClockService, config.Location()))
		for _, p := range []string{"GET /timesheet/review", "GET /timesheet/shifts/new", "POST /timesheet/shifts/new", "GET /timesheet/shifts/{id}", "POST /timesheet/shifts/{id}"} {
			mux.Handle(p, shiftReview)
		}
	}
	if scheduleService != nil && timeClockService != nil {
		// What to fix and whom to coach this week; owners and admins (#430).
		mux.Handle("GET /staff/review", protect(handlers.NewStaffReviewHandler(renderer, scheduleService, timeClockService, checklistService, taskService, config.Location())))
	}
	tasksHandler := protect(handlers.NewTasksHandler(renderer, taskService, staffService, config.Location()))
	mux.Handle("/tasks", tasksHandler)
	mux.Handle("/addtask", tasksHandler)
	mux.Handle("POST /tasks/{id}/action", tasksHandler)
	mux.Handle("POST /tasks/{id}/delete", tasksHandler)
	mux.Handle("POST /tasks/bulk", tasksHandler)
	mux.Handle("POST /tasks/{id}/comments", tasksHandler)
	mux.Handle("GET /tasks/{id}/edit", tasksHandler)
	mux.Handle("POST /tasks/{id}/edit", tasksHandler)
	mux.Handle("POST /tasks/{id}/issues", tasksHandler)
	mux.Handle("POST /tasks/{id}/issues/{issue}/status", tasksHandler)
	mux.Handle("POST /tasks/{id}/issues/{issue}/delete", tasksHandler)
	mux.Handle("GET /tasks/{id}/media/{mid}", tasksHandler)
	mux.Handle("POST /tasks/{id}/media", tasksHandler)
	mux.Handle("POST /tasks/{id}/media/{mid}/delete", tasksHandler)
	if pool != nil {
		// Seven-day launch guide: each day is a task on this board (#387).
		launchHandler := protect(handlers.NewLaunchHandler(renderer, services.NewLaunchService(repository.NewLaunchRepository(repository.New(pool)), taskService, config.Location())))
		mux.Handle("GET /launch", launchHandler)
		mux.Handle("POST /launch/start", launchHandler)
		mux.Handle("POST /launch/resume", launchHandler)
		mux.Handle("POST /launch/days/{day}/notes", launchHandler)
		mux.Handle("POST /launch/days/{day}/action", launchHandler)
		mux.Handle("POST /launch/review", launchHandler)
	}
	if pool != nil {
		// Support cases: complaints, questions, returns and warranty (#460).
		supportHandler := protect(handlers.NewSupportHandler(renderer, repository.NewSupportRepository(repository.New(pool))))
		mux.Handle("GET /support", supportHandler)
		mux.Handle("GET /support/new", supportHandler)
		mux.Handle("POST /support", supportHandler)
		mux.Handle("GET /support/{id}", supportHandler)
		mux.Handle("POST /support/{id}/notes", supportHandler)
		mux.Handle("POST /support/{id}/assign", supportHandler)
		mux.Handle("POST /support/{id}/status", supportHandler)
		mux.Handle("POST /support/{id}/resolve", supportHandler)
		mux.Handle("POST /support/{id}/reopen", supportHandler)
	}
	// Staff performance: owners and admins only (checked by the handler).
	handlers.NewPerformanceHandler(renderer, performanceService).Register(mux, protect)
	var customerDocs *services.CustomerDocService
	if pool != nil {
		customerDocs = services.NewCustomerDocService(repository.NewCustomerDocumentRepository(repository.New(pool)))
	}
	customersHandler := handlers.NewCustomersHandler(renderer, customerService).WithDocs(customerDocs)
	if pool != nil {
		customersHandler = customersHandler.WithStatements(pool, config.Location())
	}
	if customerDocs != nil {
		docsHandler := handlers.NewCustomerDocsHandler(renderer, customerDocs, customerService, mailer, baseURL, config.Location())
		owner := protect(docsHandler)
		mux.Handle("GET /customers/{id}/documents", owner)
		mux.Handle("POST /customers/{id}/documents", owner)
		mux.Handle("GET /customers/{id}/documents/{doc}", owner)
		mux.Handle("POST /customers/{id}/documents/{doc}/verify", owner)
		mux.Handle("POST /customers/{id}/documents/{doc}/delete", owner)
		mux.Handle("POST /customers/{id}/documents/request", owner)
		mux.Handle("POST /customers/{id}/documents/requests/{doc}/cancel", owner)
		// The customer's upload page: no account, a rate limit per visitor.
		docUploads := handlers.NewRateLimiter(30, time.Minute).WithStore(rateStore, "doc-upload")
		mux.Handle("GET /docs/{token}", httpsec.RateLimit(docUploads, time.Minute, docsHandler))
		mux.Handle("POST /docs/{token}", httpsec.RateLimit(docUploads, time.Minute, docsHandler))
	}
	// Review possible duplicates and merge them (#437): owners and admins.
	customerMerge := protect(handlers.NewCustomerMergeHandler(renderer, pool))
	mux.Handle("GET /customers/duplicates", customerMerge)
	mux.Handle("GET /customers/merge", customerMerge)
	mux.Handle("POST /customers/merge", customerMerge)
	mux.Handle("/customers", protect(customersHandler))
	mux.Handle("/addcustomer", protect(customersHandler))
	mux.Handle("/customers/", protect(customersHandler))
	// Add many records at once from a list or a spreadsheet (#1678, #1705).
	var listService *services.ListImportService
	if pool != nil {
		listService = &services.ListImportService{
			Repo: repository.NewListImportRepository(repository.New(pool)), Tasks: taskService, Staff: staffService,
			Customers: customerService, Products: productService, Orders: orderService, Location: config.Location(), Now: time.Now,
			Books: repository.NewBooksLock(repository.New(pool)), Schedule: scheduleService, Ledger: ledgerService,
		}
	}
	listImport := protect(handlers.NewListImportHandler(renderer, listService))
	for _, page := range []string{"/tasks", "/customers", "/orders", "/schedule", "/purchasing", "/ledger"} {
		mux.Handle(page+"/import", listImport)
		mux.Handle("GET "+page+"/import/template", listImport)
		mux.Handle("POST "+page+"/import/commit", listImport)
	}
	// Drafts and past orders from Shopify, kept apart from orders until the
	// owner confirms one (#1756).
	var importedService *services.ImportedOrderService
	if pool != nil {
		importedService = &services.ImportedOrderService{Repo: repository.NewImportedOrders(repository.New(pool)),
			Customers: customerService, Products: productService, Location: config.Location(), Now: time.Now}
	}
	importedOrders := protect(handlers.NewImportedOrdersHandler(renderer, importedService))
	mux.Handle("GET "+handlers.ImportedOrdersPath, importedOrders)
	mux.Handle(handlers.ImportedOrdersPath+"/import", importedOrders)
	mux.Handle("POST "+handlers.ImportedOrdersPath+"/import/commit", importedOrders)
	mux.Handle(handlers.ImportedOrdersPath+"/{id}", importedOrders)
	mux.Handle("POST "+handlers.ImportedOrdersPath+"/{id}/confirm", importedOrders)
	mux.Handle("POST "+handlers.ImportedOrdersPath+"/{id}/discard", importedOrders)
	products := handlers.NewProductsHandler(renderer, productService)
	if pool != nil {
		products.Online = pool
		products.Locations = pool
		products.TaxCategories = repository.NewFinanceRepository(repository.New(pool)).TaxCategories
	}
	productsHandler := protect(products)
	mux.Handle("/products", productsHandler)
	mux.Handle("/products/", productsHandler)
	if pool != nil {
		// Shelf counts for owners and admins (#432).
		counts := protect(handlers.NewStockCountHandler(renderer, pool, config.Location()))
		for _, p := range []string{"GET /products/counts", "POST /products/counts", "GET /products/counts/{id}", "POST /products/counts/{id}"} {
			mux.Handle(p, counts)
		}
	}
	if pool != nil {
		// Suppliers, purchase orders, deliveries, supplier bills and payments
		// for owners and admins (#538).
		purchasing := handlers.NewPurchasingHandler(renderer, pool, config.Location())
		purchasing.Assistant = assistantOn // offers "Scan an invoice" only where Aum can read one
		// Invoice photo needs the plan check even when field drafting is off (#1751).
		purchasing.Register(mux, protectWith(func() bool { return assistantOn || render.AumDrafting() }))
		// What is owed to suppliers, statements, payments and credits (#1732).
		handlers.NewPayablesHandler(renderer, pool, config.Location()).Register(mux, protect)
		// A delivery with its bill and payment in one step (#1733).
		handlers.NewPurchaseBuyHandler(renderer, pool, config.Location()).Register(mux, protect)
		handlers.NewBulkEditHandler(renderer, repository.NewBulkEditRepository(repository.New(pool)), config.Location()).Register(mux, protect)
	}
	if pool != nil {
		// Review and confirm the tasks from a saved business plan (#413).
		planTasks := protect(handlers.NewPlanTasksHandler(renderer, repository.New(pool)))
		mux.Handle("GET "+handlers.PlanTasksPath, planTasks)
		mux.Handle("POST "+handlers.PlanTasksPath, planTasks)
		// Three cost and demand checks for a pricing scenario (#386).
		pricing := protect(handlers.NewPricingCheckHandler(renderer, pool, config.Location()))
		for _, p := range []string{"GET /pricing-checks", "POST /pricing-checks", "GET /pricing-checks/{id}", "POST /pricing-checks/{id}"} {
			mux.Handle(p, pricing)
		}
	}
	catalogHandler := protect(handlers.NewCatalogHandler(renderer, catalogService, customerService, productService))
	mux.Handle("/products/catalog", catalogHandler)
	mux.Handle("/products/catalog.pdf", catalogHandler)
	mux.Handle("/products/catalog/send", catalogHandler)
	addProduct := handlers.NewAddProductHandler(renderer, productService)
	if pool != nil {
		addProduct.TaxCategories = repository.NewFinanceRepository(repository.New(pool)).TaxCategories
	}
	mux.Handle("/addproduct", protect(addProduct))
	importPages := handlers.NewImportProductsHandler(renderer, productService)
	if productService != nil {
		if pool != nil {
			importPages.WithImports(newProductImports(pool))
		}
		importProducts := protect(importPages)
		mux.Handle("/products/import", importProducts)
		mux.Handle("/products/import/", importProducts)
	}
	var pickupRepo *repository.PickupWorkflowRepository
	if pool != nil {
		pickupRepo = repository.NewPickupWorkflowRepository(repository.New(pool))
	}
	ordersHandler := protect(handlers.NewOrdersHandler(renderer, orderService, customerService, productService, config.Location()).WithPickups(pickupRepo))
	mux.Handle("/orders", ordersHandler)
	mux.Handle("/orders/", ordersHandler)
	// Order lookup and history: more specific than /orders/, so it is routed first.
	var orderTimelineService *services.OrderTimelineService
	if pool != nil {
		orderTimelineService = services.NewOrderTimelineService(repository.NewOrderRepository(repository.New(pool)), repository.NewOrderTimelineRepository(repository.New(pool)))
	}
	timelineHandler := protect(handlers.NewOrderTimelineHandler(renderer, orderTimelineService, config.Location()))
	mux.Handle("GET /orders/find", timelineHandler)
	mux.Handle("GET /orders/{id}/timeline", timelineHandler)
	pickupQueue := protect(handlers.NewPickupQueueHandler(renderer, pickupRepo, mailer, config.Location()).WithBaseURL(baseURL))
	mux.Handle("GET "+handlers.PickupQueuePath, pickupQueue)
	mux.Handle("POST "+handlers.PickupQueuePath+"/{id}", pickupQueue)
	mux.Handle("GET "+handlers.PickupReviewPath, protect(handlers.NewPickupReviewHandler(renderer, pickupRepo, config.Location())))
	if pool != nil {
		// Business settings: tax, pricing and the financial year (#1535).
		finance := protect(handlers.NewBusinessSettingsHandler(renderer,
			services.NewFinanceService(repository.NewFinanceRepository(repository.New(pool))), config.Location()))
		for _, p := range []string{"GET /settings/business", "POST /settings/business", "POST /settings/business/preview",
			"POST /settings/business/access", "GET /settings/business/tax-categories", "POST /settings/business/tax-categories", "GET /settings/business/summary", "GET /settings/business/summary.csv"} {
			mux.Handle(p, finance)
		}
	}
	mux.Handle("/addorder", ordersHandler)
	mux.Handle("/addorder/", ordersHandler) // /addorder/tax
	// Park and resume a counter sale (#443). More specific than /addorder/.
	if pool != nil {
		parked := protect(&handlers.ParkedSalesHandler{Sales: &services.ParkedSales{
			Store: repository.NewParkedSales(repository.New(pool)), Products: productService,
		}})
		mux.Handle("GET /addorder/parked", parked)
		mux.Handle("POST /addorder/parked", parked)
		mux.Handle("POST /addorder/parked/{id}/{action}", parked)
	}
	// The command bar's server contract (#565). Off unless a Claude API key
	// is set; it only proposes drafts and queries, it never saves.
	if assistantOn {
		commands := handlers.NewRateLimiter(20, time.Minute).WithStore(rateStore, "assistant")
		model := assistant.NewClaude(aumCfg.APIKey, aumCfg.Model, aiSpend.Option())
		// Aum is part of Intelligent (#730): Free, or the first month,
		// or a plan, checked on the server for every request. Saved
		// drafts stay reviewable after the month ends.
		ents := services.NewEntitlementService(repository.NewEntitlementRepository(repository.New(pool)))
		aum := func(h http.Handler) http.Handler {
			return protectAPI(handlers.RequireFeature(ents, domain.FeatureAum, h))
		}
		addProduct.PhotoAI = true
		router := &assistant.Router{
			Model:    newAssistantModel(),
			Catalog:  productService,
			Location: config.Location(),
			Timeout:  aumCfg.Timeout,
		}
		// Profit answers use the dashboard's own calculation (#568).
		if p, ok := repository.NewDashboardRepository(repository.New(pool)).(assistant.ProfitReader); ok {
			router.Profits = p
		}
		assistantHandler := handlers.NewAssistantHandler(router)
		saleDrafts := &services.SaleDrafts{
			Drafts: repository.NewAssistantDrafts(repository.New(pool)), Orders: orderService, Products: productService,
		}
		assistantHandler.Drafts = saleDrafts
		// Aum's typed tools run through one durable, idempotent executor
		// (#641); the command bar saves its sale drafts through it too.
		// Business memory (#642): Aum recalls what a business confirmed and
		// can only propose something new; a person confirms, corrects or
		// forgets it on /aum/memory.
		memoryStore := aummemory.NewStore(pool)
		tools, err := newAumRegistry(saleDrafts, productService, pool, memoryStore, aumtools.AssistantTools(router, model)...)
		if err != nil {
			log.Fatalf("aum tool registry: %v", err)
		}
		execStore := aumtools.NewPGStore(pool)
		// The plan is read from the database at every dispatch (#911), not
		// only by the route's middleware: objectives and replays go through
		// the executor too.
		aumPlans := services.AumPlans{Subs: repository.NewSubscriptionRepository(repository.New(pool)), Ents: ents}
		executor := &aumtools.Executor{Tools: tools, Store: execStore, Plans: aumPlans}
		assistantHandler.Exec = executor
		// The photo routes run supplier_invoice and product_photo through
		// the executor too (#961).
		if goOnline != nil {
			goOnline.Draft = handlers.ExecProductPhoto(executor)
		}
		mux.Handle("POST /assistant/product-photo", aum(httpsec.RateLimit(commands, time.Minute, handlers.WithIdempotencyKey(handlers.ProductPhotoHandler(handlers.ExecProductPhoto(executor))))))
		// Menus become product drafts the owner checks (#1103). The page
		// itself checks the plan and says so in words, not JSON.
		if importPages.Imports != nil {
			importPages.Imports.WithMenus(model)
			importPages.Ents = ents
			mux.Handle("POST /products/import/menu", protect(httpsec.RateLimit(commands, time.Minute, importPages)))
		}
		mux.Handle("POST "+handlers.InvoicePhotoPath, aum(httpsec.RateLimit(commands, time.Minute, handlers.WithIdempotencyKey(handlers.InvoicePhotoHandler(handlers.ExecInvoicePhoto(executor))))))
		toolsHandler := &handlers.AumToolsHandler{Exec: executor}
		mux.Handle("POST /assistant/tools/{tool}", aum(httpsec.RateLimit(commands, time.Minute, http.HandlerFunc(toolsHandler.ServeRun))))
		// Status and cancel stay available after the month ends so a
		// business can still see and stop its own request; the executor
		// checks membership on every call.
		executions := protectAPI(httpsec.RateLimit(commands, time.Minute, http.HandlerFunc(toolsHandler.ServeExecution)))
		mux.Handle("GET /assistant/executions/{key}", executions)
		mux.Handle("POST /assistant/executions/{key}/{action}", executions)
		// Multi-step objectives run on that executor (#641). Like cancel
		// above they stay reachable after the month ends, so a business can
		// still see, approve or stop its own work. Every step is checked
		// when it runs, not only at submit: the executor rechecks
		// membership, and the engine refuses the step if the plan no longer
		// includes Aum.
		engine := &aumtools.Engine{
			Runner: executor, Tools: tools, Store: aumtools.NewPGObjectives(pool), Roles: execStore,
			Plans: aumPlans, Claims: executor,
		}
		aumEngine.Store(engine)
		objectives := &handlers.AumObjectivesHandler{Engine: engine}
		objectiveRoute := func(h http.HandlerFunc) http.Handler {
			return protectAPI(httpsec.RateLimit(commands, time.Minute, h))
		}
		mux.Handle("POST /assistant/objectives", aum(httpsec.RateLimit(commands, time.Minute, http.HandlerFunc(objectives.ServeSubmit))))
		mux.Handle("GET /assistant/objectives", objectiveRoute(objectives.ServeList))
		mux.Handle("GET /assistant/objectives/summary", objectiveRoute(objectives.ServeSummary))
		mux.Handle("GET /assistant/objectives/{id}", objectiveRoute(objectives.ServeObjective))
		mux.Handle("GET /assistant/objectives/{id}/{action}", objectiveRoute(objectives.ServeObjective))
		mux.Handle("POST /assistant/objectives/{id}/{action}", objectiveRoute(objectives.ServeObjective))
		mux.Handle("POST /assistant/objectives/{id}/steps/{ref}/{decision}", objectiveRoute(objectives.ServeDecision))
		// The sessions page (#950) reads through the same engine, so who
		// sees which session is the engine's rule.
		sessions := &handlers.AumSessionsHandler{Renderer: renderer, Sessions: engine, Notices: aumtools.NewPGNotices(pool)}
		// Starting a session from plain words (#969): the planner drafts
		// a plan from its catalog only; the engine validates and runs it.
		// Same plan check and rate limit as POST /assistant/objectives.
		planner := &aumtools.Planner{
			Model:   aumtools.NewClaudePlanner(aumCfg.APIKey, aumCfg.Model, aiSpend.Option()),
			Tools:   tools,
			Catalog: aumtools.DefaultPlannerCatalog(),
		}
		sessions.Start = func(ctx context.Context, actor aumtools.Actor, key, job string) (aumtools.Objective, error) {
			obj, _, _, err := engine.StartFromWords(ctx, actor, key, job, planner)
			return obj, err
		}
		mux.Handle("GET /aum/sessions", protect(sessions))
		mux.Handle("POST /aum/sessions", aum(httpsec.RateLimit(commands, time.Minute, http.HandlerFunc(sessions.ServeStart))))
		sessionAction := protect(httpsec.RateLimit(commands, time.Minute, http.HandlerFunc(sessions.ServeAction)))
		mux.Handle("POST /aum/sessions/{id}/cancel", sessionAction)
		mux.Handle("POST /aum/sessions/{id}/steps/{ref}/{decision}", sessionAction)
		mux.Handle("POST /assistant/command", aum(httpsec.RateLimit(commands, time.Minute, assistantHandler)))
		// A person reviews and corrects what Aum remembers. These stay
		// available after the month ends: a person can always see and
		// delete what is stored (no entitlement check, session and CSRF
		// only); the store checks membership and ownership every call.
		memoryRoutes := protectAPI(httpsec.RateLimit(commands, time.Minute, &handlers.AumMemoryHandler{Store: memoryStore}))
		mux.Handle("GET /aum/memory", memoryRoutes)
		mux.Handle("POST /aum/memory", memoryRoutes)
		mux.Handle("POST /aum/memory/{id}/{action}", memoryRoutes)
		drafts := protect(http.HandlerFunc(assistantHandler.ServeDraft))
		mux.Handle("GET /assistant/drafts/{id}", drafts)
		mux.Handle("POST /assistant/drafts/{id}", drafts)
		mux.Handle("POST /assistant/drafts/{id}/{action}", drafts)
	}
	// The website helper on public pages (issue 595): no sign-in, no
	// business data, strict per-visitor and site-wide limits.
	if api.PublicAssistantEnabled() {
		mux.Handle("POST /assistant/ask", &handlers.PublicAssistantHandler{
			Visitor: &assistant.Visitor{
				Model:   newVisitorModel(),
				Facts:   handlers.PublicFacts(api.SupportEmail()),
				Pages:   handlers.PublicPages(),
				Timeout: aumCfg.Timeout,
			},
			PerMinute: handlers.NewRateLimiter(6, time.Minute).WithStore(rateStore, "ask-minute"),
			PerDay:    handlers.NewRateLimiter(40, 24*time.Hour).WithStore(rateStore, "ask-day"),
			Sitewide:  handlers.NewRateLimiter(2000, 24*time.Hour).WithStore(rateStore, "ask-site"),
		})
	}
	invoices := handlers.NewInvoicesHandler(renderer, invoiceService)
	if pool != nil {
		// Email invoices from the page; at most 60 per business an hour.
		invoiceEmails := repository.NewInvoiceEmailStore(repository.New(pool))
		mailer := newInvoiceMailer(pool, invoiceService)
		mailer.Limit = handlers.NewRateLimiter(60, time.Hour).WithStore(rateStore, "invoice-email")
		invoices.WithEmail(mailer, invoiceEmails)
	}
	invoicesHandler := protect(invoices)
	mux.Handle("/invoices", invoicesHandler)
	mux.Handle("/invoices/", invoicesHandler)
	// Accountant CSV export (#419). ACCOUNTANT_EXPORT_DISABLED=true turns it
	// off without a deploy; it only reads, so turning it off loses nothing.
	accountantExport := pool != nil && os.Getenv("ACCOUNTANT_EXPORT_DISABLED") != "true"
	execHandler := handlers.NewExecutiveHandler(renderer, reportService).WithAccountantExport(accountantExport)
	if pool != nil {
		// Targets against the real figures, for owners and admins (#465).
		targetRepos := repository.New(pool)
		targetService := services.NewTargetService(repository.NewTargetRepository(targetRepos), reportService, repository.NewTeamRepository(targetRepos))
		execHandler.WithTargets(targetService).WithTaxCategories(repository.NewFinanceRepository(targetRepos).TaxCategories)
		mux.Handle("GET /executive/tax", protect(&handlers.TaxReportHandler{Renderer: renderer, Reports: reportService, DB: pool}))
		targetsHandler := protect(handlers.NewTargetsHandler(renderer, targetService))
		mux.Handle("GET /targets", targetsHandler)
		mux.Handle("POST /targets", targetsHandler)
		mux.Handle("POST /targets/{id}/approve", targetsHandler)
		mux.Handle("POST /targets/{id}/revise", targetsHandler)
	}
	mux.Handle("/executive", protect(execHandler))
	// Every product sold in a date range, with its profit (#1653).
	mux.Handle("GET /executive/products", protect(http.HandlerFunc(execHandler.Products)))
	// Another register's sales report, read and never saved (#1677).
	registerReport := protect(handlers.NewRegisterReportHandler(renderer, productService, ledgerService, config.Location()))
	mux.Handle("/register-report", registerReport)
	mux.Handle("/register-report/", registerReport)
	if accountantExport {
		mux.Handle("GET /executive/export.csv", protect(handlers.NewAccountantExportHandler(pool)))
	}
	ledgerPage := handlers.NewLedgerHandler(renderer, ledgerService)
	if pool != nil {
		ledgerPage = ledgerPage.WithBooks(repository.NewBooksLock(repository.New(pool)))
		// How food cost reaches the books (#1540).
		foodStore := repository.NewFoodCostRepository(repository.New(pool))
		ledgerPage.FoodCosts = foodStore
		foodCosts := protect(&handlers.FoodCostsHandler{Renderer: renderer, Store: foodStore, Period: reportService.MonthToDate})
		mux.Handle("GET "+handlers.FoodCostsPath, foodCosts)
		mux.Handle("POST "+handlers.FoodCostsPath+"/method", foodCosts)
		mux.Handle("POST "+handlers.FoodCostsPath+"/estimates", foodCosts)
	}
	ledgerHandler := protect(ledgerPage)
	mux.Handle("/ledger", ledgerHandler)
	mux.Handle("/ledger/", ledgerHandler)
	var drawerStore handlers.CashDrawerStore
	if pool != nil {
		drawerStore = repository.NewCashDrawerStore(repository.New(pool))
	}
	mux.Handle("/cash-drawer", protect(handlers.NewCashDrawerHandler(renderer, drawerStore, config.Location())))
	var openingStore handlers.CashOpeningStore
	if pool != nil {
		openingStore = repository.NewCashDrawerStore(repository.New(pool))
	}
	mux.Handle("/cash-opening", protect(handlers.NewCashOpeningHandler(renderer, openingStore)))
	payrollHandler := protect(handlers.NewPayrollHandler(renderer, payrollService))
	mux.Handle("/payroll", payrollHandler)
	mux.Handle("/payroll/", payrollHandler)
	// Daily digest settings (#63).
	_, mailOff := mail.FromEnv().(mail.Disabled)
	var digestPrefs handlers.DigestPrefs
	if pool != nil {
		digestPrefs = repository.NewDigestStore(repository.New(pool))
	}
	mux.Handle("/notifications", protect(handlers.NewNotificationsHandler(renderer, digestPrefs, !mailOff)))
	// Export everything, or delete the business (#62). Export and delete
	// stay reachable after a trial ends, so nobody is locked in.
	var workspaceData handlers.WorkspaceData
	if pool != nil {
		workspaceData = withCertCleanup(repository.NewWorkspaceDataStore(repository.New(pool)), pool)
	}
	dataHandler := pages(handlers.NewDataHandler(renderer, workspaceData, config.Location()))
	mux.Handle("/data", dataHandler)
	mux.Handle("/data/", dataHandler)
	var auditStore handlers.AuditReader
	if pool != nil {
		auditStore = repository.NewAuditStore(repository.New(pool))
	}
	mux.Handle("/data/audit", pages(handlers.NewAuditHandler(renderer, auditStore, config.Location())))
	// Two-factor sign-in settings (#468). Open when saving is paused, so
	// nobody is kept from securing their account. Mounted with staffPages
	// so a platform admin with no business can protect that account too
	// (#1118); anyone else with no business is still sent to setup.
	twoFactorSettings := staffPages(&handlers.TwoFactorHandler{Renderer: renderer, Service: twoFactorService, Sessions: onboardingService, SecureOff: devMode})
	mux.Handle(handlers.TwoFactorSettingsPath, twoFactorSettings)
	mux.Handle(handlers.TwoFactorSettingsPath+"/", twoFactorSettings)
	mux.Handle("/team", protect(teamHandler))
	mux.Handle("/team/", protect(teamHandler))
	mux.Handle("/invite", teamHandler)
	// Billing is reachable even when saving is paused, so an ended trial
	// can subscribe. The Stripe webhook is public and checks Stripe's
	// signature instead of a session.
	// The page shows the same entitlement the server enforces (#730): the
	// complimentary first month of Intelligent and its end, or Free.
	billingPage := handlers.NewBillingHandler(renderer, billingService)
	if pool != nil {
		billingPage.WithEntitlements(services.NewEntitlementService(repository.NewEntitlementRepository(repository.New(pool))))
		if aiSpend != nil {
			billingPage.WithAISpend(aiSpend)
		}
	}
	billingHandler := withDeadline(stripeBudget, billingPage)
	mux.Handle("/billing", pages(billingHandler))
	// In-app feedback (any signed-in user, even read-only) and the team's
	// inbox (ADMIN_EMAILS only).
	feedback := handlers.NewFeedbackHandler(renderer, feedbackService)
	feedback.Limit.WithStore(rateStore, "feedback")
	mux.Handle("POST /feedback", pages(feedback))
	staffFeedback := staffPages(feedback)
	mux.Handle("/admin/feedback", staffFeedback)
	mux.Handle("/admin/feedback/", staffFeedback)
	mux.Handle("/billing/", pages(billingHandler))
	mux.Handle("/stripe/webhook", withDeadline(stripeBudget, handlers.NewStripeWebhookHandler(billingService)))
	// AumKeeper staff activate "pay in person" orders (ADMIN_EMAILS).
	adminBilling := staffPages(handlers.NewAdminBillingHandler(renderer, billingService))
	mux.Handle("/admin/billing", adminBilling)
	mux.Handle("/admin/billing/", adminBilling)
	// The pricing notice to existing businesses, platform admins only (#145).
	// It sends nothing until an admin picks businesses and types SEND.
	if pool != nil {
		notices := handlers.NewPricingNoticeHandler(renderer, repository.NewPricingNoticeStore(repository.New(pool)), billingService, mailer)
		notices.Support = api.SupportEmail()
		notices.Loc = config.Location()
		noticePage := staffPages(notices)
		mux.Handle("GET /admin/pricing-notice", noticePage)
		mux.Handle("POST /admin/pricing-notice/send", noticePage)
		mux.Handle("POST /admin/pricing-notice/test", noticePage)
		mux.Handle("POST /admin/pricing-notice/sales-test", noticePage)
	}
	// Operation Clean Slate (#1048, #1116), platform admins only: the
	// read-only inventory and dry run are always there; removal stays off
	// until the founder's approved list (CLEAN_SLATE_APPROVED_IDS) is set.
	if pool != nil {
		approved, badApproved := handlers.ParseApprovals(os.Getenv("CLEAN_SLATE_APPROVED_IDS"))
		protected, badProtected := handlers.ParseIDList(os.Getenv("CLEAN_SLATE_PROTECTED_IDS"))
		if len(badApproved) > 0 || len(badProtected) > 0 {
			// A list that can't be read in full is not the founder's list.
			log.Printf("⚠️ clean slate: unreadable entries (approved %v, protected %v); removal stays off", badApproved, badProtected)
			approved = nil
		}
		cleanSlate := handlers.NewCleanSlateHandler(renderer, repository.NewCleanSlateStore(repository.New(pool)), billingService.IsAdmin,
			repository.RemovalPolicy{Approved: approved, Protected: protected})
		cleanSlate.Loc = config.Location()
		cleanSlatePage := staffPages(cleanSlate)
		mux.Handle("GET /admin/clean-slate", cleanSlatePage)
		mux.Handle("GET /admin/clean-slate/preview", cleanSlatePage)
		mux.Handle("POST /admin/clean-slate/remove", cleanSlatePage)
	}
	// Private unclaimed business workspaces, staff only (#868).
	if pool != nil {
		prospects := staffPages(handlers.NewAdminProspectsHandlerWithClaims(pool, billingService.IsAdmin, ownerClaims, baseURL))
		claimHandler := handlers.NewOwnerClaimHandler(ownerClaims, baseURL, devMode)
		mux.Handle("GET /claim/{token}", claimHandler)
		mux.Handle("POST /claim/{token}", claimHandler)
		mux.Handle("POST /admin/prospects/{id}/claim", prospects)
		mux.Handle("POST /admin/prospects/{id}/claim/revoke", prospects)
		mux.Handle("GET /admin/prospects", prospects)
		mux.Handle("POST /admin/prospects", prospects)
		mux.Handle("POST /admin/prospects/{id}/import-delfina", prospects)
		mux.Handle("POST /admin/prospects/prepare", prospects)
		mux.Handle("POST /admin/prospects/{id}/import-draft", prospects)
		mux.Handle("GET /admin/prospects/{id}/preview", prospects)
		mux.Handle("GET /admin/prospects/{id}/edit", prospects)
		mux.Handle("GET /admin/prospects/{id}/design", prospects)
		mux.Handle("POST /admin/prospects/{id}/design", prospects)
		// Routines for a store, as estimates and drafts (#1683). Its own
		// handler: it needs the routines service.
		supportRoutines := staffPages(handlers.NewSupportRoutinesHandler(pool, billingService.IsAdmin, routineService))
		mux.Handle("GET /admin/prospects/{id}/routines", supportRoutines)
		mux.Handle("POST /admin/prospects/{id}/routines", supportRoutines)
		mux.Handle("POST /admin/prospects/{id}/info", prospects)
		mux.Handle("POST /admin/prospects/{id}/items/{item}/edit", prospects)
		mux.Handle("POST /admin/prospects/{id}/items/{item}/remove", prospects)
		mux.Handle("GET /admin/prospects/{id}/package", pages(handlers.NewAdminProspectPackageHandler(pool, billingService.IsAdmin)))
	}
	// The owner questionnaire (#1570): the owner's private link, the signed-in
	// owner's approval, and staff's progress page.
	if pool != nil {
		answers := handlers.NewQuestionnaireHandler(pool, strings.HasPrefix(baseURL, "https://"))
		for _, route := range []string{"GET /answers", "POST /answers/save", "POST /answers/file", "POST /answers/file/remove", "POST /answers/send", "POST /answers/reopen"} {
			mux.Handle(route, answers)
		}
		ownerAnswers := protect(handlers.NewQuestionnaireOwnerHandler(pool))
		mux.Handle("GET /online-store/answers", ownerAnswers)
		mux.Handle("POST /online-store/answers", ownerAnswers)
		mux.Handle("GET /online-store/answers/file/{id}", ownerAnswers)
		staffAnswers := staffPages(handlers.NewQuestionnaireAdminHandler(pool, billingService.IsAdmin, baseURL))
		mux.Handle("GET /admin/questionnaires", staffAnswers)
		mux.Handle("POST /admin/questionnaires", staffAnswers)
		mux.Handle("GET /admin/questionnaires/{id}", staffAnswers)
		mux.Handle("GET /admin/questionnaires/{id}/file/{file}", staffAnswers)
		mux.Handle("POST /admin/questionnaires/{id}/link", staffAnswers)
		mux.Handle("POST /admin/questionnaires/{id}/stop", staffAnswers)
		mux.Handle("POST /admin/questionnaires/{id}/prepare", staffAnswers)
	}
	// Aum Influencer registration (#1209, AI01-1): the person's own page for
	// anyone signed in, business or not, and staff verification of
	// credentials (ADMIN_EMAILS only).
	if pool != nil {
		// Assignments (#1212, #1213) issue and revoke ordinary access
		// grants. The registry here only says which tools an owner may name;
		// it runs nothing, so it needs no AI key and no plan check.
		grantTools, err := newAumRegistry(&services.SaleDrafts{}, productService, nil, nil)
		if err != nil {
			log.Fatalf("aum tool registry: %v", err)
		}
		grantStore := aumtools.NewPGStore(pool)
		assignments := &aumtools.Assignments{Exec: &aumtools.Executor{Tools: grantTools, Store: grantStore}, Store: grantStore}
		influencer := handlers.RequireSignedIn(onboardingService, handlers.NewInfluencerHandler(pool, assignments))
		mux.Handle("GET /influencer", influencer)
		mux.Handle("POST /influencer", influencer)
		mux.Handle("POST /influencer/withdraw", influencer)
		mux.Handle("POST /influencer/credentials", influencer)
		mux.Handle("POST /influencer/credentials/{id}/remove", influencer)
		myAssignments := handlers.RequireSignedIn(onboardingService, &handlers.InfluencerAssignmentsHandler{Assignments: assignments})
		mux.Handle("GET /influencer/assignments", myAssignments)
		mux.Handle("POST /influencer/assignments/{id}/{action}", myAssignments)
		mux.Handle("POST /influencer/assignments/{id}/deliverables/{n}/{action}", myAssignments)
		businessAssignments := protect(handlers.NewAssignmentsHandler(assignments, config.Location()))
		mux.Handle("GET /assignments", businessAssignments)
		mux.Handle("POST /assignments", businessAssignments)
		mux.Handle("POST /assignments/{id}/{action}", businessAssignments)
		mux.Handle("POST /assignments/{id}/deliverables/{n}/{action}", businessAssignments)
		adminInfluencers := staffPages(handlers.NewAdminInfluencersHandler(pool, billingService.IsAdmin))
		mux.Handle("GET /admin/influencers", adminInfluencers)
		adminRepo := repository.NewAdminRepository(repository.New(pool))
		mux.Handle("GET "+handlers.AdminAdvicePath, staffPages(handlers.NewAdminAdviceHandler(handlers.AdminAdvice{
			IsAdmin: billingService.IsAdmin,
			Score:   repository.NewAdviceRepository(pool).Score,
			Timing:  func(ctx context.Context) ([]growth.TaskRow, error) { return growth.TaskReport(ctx, pool) },
			AICost:  func(ctx context.Context) (domain.AIEconomics, error) { return adminRepo.AIEconomics(ctx, time.Now()) },
		})))
		mux.Handle("POST /admin/influencers/credentials/{id}/verify", adminInfluencers)
	}
	// AumKeeper staff's overview of every business (ADMIN_EMAILS).
	adminHandler := handlers.NewAdminHandler(renderer, adminService, billingService, config.Location())
	adminHandler.Growth = func(ctx context.Context) ([3]int64, error) {
		var counts [3]int64
		if pool == nil {
			return counts, fmt.Errorf("growth database unavailable")
		}
		err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE event_type = 'workspace_created'), count(*) FILTER (WHERE event_type = 'first_paid_sale'), count(*) FILTER (WHERE event_type = 'in_person_plan_activated') FROM growth_conversion_events`).Scan(&counts[0], &counts[1], &counts[2])
		return counts, err
	}
	if pool != nil {
		adminHandler.Journey = func(ctx context.Context) ([]growth.PathRow, error) {
			return growth.Report(ctx, pool, time.Now())
		}
		adminHandler.GoOnline = func(ctx context.Context) (repository.OnboardingFunnel, error) {
			return repository.OnboardingFunnelSince(ctx, pool, growth.ReportDays)
		}
		adminHandler.Funnel = func(ctx context.Context) (growth.Funnel, error) {
			return growth.FunnelReport(ctx, pool, time.Now())
		}
		adminHandler.TaskTiming = func(ctx context.Context) ([]growth.TaskRow, error) {
			return growth.TaskReport(ctx, pool)
		}
		adminHandler.Success = func(ctx context.Context) ([]success.Customer, bool, error) {
			return success.Load(ctx, pool, time.Now())
		}
		adminHandler.SuccessWeeks = func(ctx context.Context) ([]success.Week, error) {
			return success.Weekly(ctx, pool, time.Now())
		}
		adminHandler.Incidents = func(ctx context.Context) (aumai.Inbox, error) {
			return aumai.LoadInbox(ctx, pool, time.Now())
		}
		adminHandler.IncidentAct = func(ctx context.Context, id int64, action string, userID int64) error {
			return aumai.Act(ctx, pool, id, action, userID, time.Now())
		}
	}
	if aiSpend != nil {
		adminHandler.PricedModel = aiSpend.Config.Prices.Has
	}
	if pool != nil {
		// Live stores for the staff-only store check (#1198), never public.
		adminHandler.LiveStores = func(ctx context.Context) ([]repository.LiveStore, error) {
			return repository.LiveStores(ctx, pool, 5000)
		}
	}
	adminOverview := staffPages(adminHandler)
	mux.Handle("GET /admin/growth", adminOverview)
	mux.Handle("GET /admin/success", adminOverview)
	mux.Handle("POST /admin/success/incidents/", adminOverview)
	mux.Handle("GET /admin/ai-economics", adminOverview)
	mux.Handle("GET /admin/hq", adminOverview)
	mux.Handle("GET /admin", adminOverview)
	mux.Handle("GET /admin/businesses.csv", adminOverview)
	mux.Handle("GET /admin/stores/live.json", adminOverview)
	mux.Handle("GET /admin/users", adminOverview)
	mux.Handle("/auth/", onboardingHandler)
	mux.Handle("/onboarding", onboardingHandler)

	if staffService != nil {
		mux.Handle("/addstaff", protect(handlers.NewAddStaffHandler(renderer, staffService)))
		editStaff := protect(handlers.NewEditStaffHandler(renderer, staffService))
		staffBulk := protect(handlers.NewStaffBulkHandler(renderer, staffService))
		mux.Handle("/staffs/import", staffBulk)
		mux.Handle("POST /staffs/import/commit", staffBulk)
		mux.Handle("/staffs/{id}/edit", editStaff)
		mux.Handle("POST /staffs/{id}/delete", editStaff)
	} else {
		mux.HandleFunc("/addstaff", dbUnavailable)
		mux.HandleFunc("/staffs/import", dbUnavailable)
		mux.HandleFunc("POST /staffs/import/commit", dbUnavailable)
		mux.HandleFunc("/staffs/{id}/edit", dbUnavailable)
		mux.HandleFunc("POST /staffs/{id}/delete", dbUnavailable)
	}

	return shopHosts.route(handlers.StoreSessions(storeService, secure, mux), shopMux)
}

// newInvoiceMailer emails invoices to customers through SMTP (#64).
func newInvoiceMailer(pool *pgxpool.Pool, invoices *services.InvoiceService) *invoicemail.Mailer {
	return &invoicemail.Mailer{
		Store:    repository.NewInvoiceEmailStore(repository.New(pool)),
		Invoices: services.InvoiceMailSource{InvoiceService: invoices},
		Mail:     mail.FromEnv(),
		Loc:      config.Location(),
	}
}

// cardCheckoutConfigured reports whether card checkout is set up, by the
// same rule the billing page uses (BillingService.Enabled), without the
// mailer or the startup warnings. Emails use it so they never offer a
// card while Stripe is off (#1151).
func cardCheckoutConfigured() bool {
	return services.NewBillingService(nil, stripeClient(), stripeConfig()).Enabled()
}

// newBillingService sets up Stripe billing from STRIPE_SECRET_KEY,
// STRIPE_PRICE_ID and STRIPE_WEBHOOK_SECRET. With no secret key the
// billing page still shows the plan, but checkout is disabled.
func newBillingService(repos *repository.Repositories) *services.BillingService {
	cfg := stripeConfig()
	api := stripeClient()
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), api, cfg).
		WithPlanPayments(repository.NewPlanPaymentRepository(repos))
	switch {
	case api == nil:
		log.Println("⚠️ STRIPE_SECRET_KEY not set: checkout is disabled")
	case !svc.Enabled():
		log.Println("⚠️ STRIPE_PRICE_ID or BASE_URL not set: checkout is disabled")
	}
	if api != nil && cfg.WebhookSecret == "" {
		log.Println("⚠️ STRIPE_WEBHOOK_SECRET not set: payments will not activate workspaces")
	}
	return svc
}

// newAssistantModel builds the assistant's model; tests swap it for a
// scripted one.
var newAssistantModel = func() assistant.Interpreter {
	c := aumConfig()
	return assistant.NewClaude(c.APIKey, c.Model, aiSpend.Option())
}

// aumConfig is Aum's provider configuration from the environment (#901).
func aumConfig() config.Assistant {
	c, _ := config.AssistantFromEnv(os.Getenv)
	return c
}

// aiSpend meters and caps model calls (#905). Set once the database is up;
// nil (no database) still honours AI_SPEND_KILL.
var aiSpend *aispend.Guard

// newGuideModel builds the model that drafts field values; tests swap it.
var newGuideModel = func() handlers.GuideModel {
	c := aumConfig()
	return assistant.NewClaude(c.APIKey, c.Model, aiSpend.Option())
}

// newVisitorModel builds the website helper's model; tests swap it.
var newVisitorModel = func() assistant.VisitorModel {
	c := aumConfig()
	return assistant.NewClaude(c.APIKey, c.PublicModel, aiSpend.Option())
}

func dbUnavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "30")
	http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
}

// swapHandler serves whichever router was set last; safe for concurrent use.
type swapHandler struct {
	current atomic.Pointer[http.Handler]
}

func (s *swapHandler) set(h http.Handler) { s.current.Store(&h) }

func (s *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*s.current.Load()).ServeHTTP(w, r)
}

// retryUntil calls fn until it succeeds, waiting first, 2*first, ... up to
// max between attempts. It returns nil on success, or ctx.Err() once ctx is
// cancelled.
func retryUntil(ctx context.Context, what string, first, max time.Duration, fn func(context.Context) error) error {
	delay := first
	for attempt := 1; ; attempt++ {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("⏳ %s not ready (attempt %d): %v; retrying in %s", what, attempt, err, delay)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		if delay *= 2; delay > max {
			delay = max
		}
	}
}

// storePINKey is the HMAC key for store login PINs (STORE_PIN_KEY, at least
// 32 bytes). Development gets a fixed key; production without one turns
// PINs off rather than storing guessable hashes.
func storePINKey(dev bool) []byte {
	if k := os.Getenv("STORE_PIN_KEY"); len(k) >= 32 {
		return []byte(k)
	}
	if dev {
		return []byte("aumkeeper-development-store-pin-key-not-secret")
	}
	log.Println("⚠️ STORE_PIN_KEY is not set (32+ characters): store login PINs are off")
	return nil
}

// industrySitemap lists the shop-type pages for /sitemap.xml.
func industrySitemap() string {
	var b strings.Builder
	for _, slug := range handlers.IndustrySlugs {
		b.WriteString("  <url><loc>https://aumkeeper.com/for/" + slug + "</loc></url>\n")
	}
	return b.String()
}

// stripeConfig is the billing configuration read from the environment.
func stripeConfig() services.BillingConfig {
	return services.BillingConfig{
		PriceID:           os.Getenv("STRIPE_PRICE_ID"),
		SpecialistPriceID: os.Getenv("STRIPE_SPECIALIST_PRICE_ID"),
		WebhookSecret:     os.Getenv("STRIPE_WEBHOOK_SECRET"),
		BaseURL:           os.Getenv("BASE_URL"),
		SalesEmail:        os.Getenv("SALES_EMAIL"),
		AdminEmails:       strings.Split(os.Getenv("ADMIN_EMAILS"), ","),
	}
}

// stripeClient is the Stripe client from STRIPE_SECRET_KEY, or nil when
// the key is unset (card checkout off).
func stripeClient() services.StripeAPI {
	key := os.Getenv("STRIPE_SECRET_KEY")
	if config.Staging() {
		var err error
		if key, err = config.StagingStripeKey(key); err != nil {
			log.Printf("⚠️ %v", err)
		}
	}
	if key == "" {
		return nil
	}
	return billing.NewClient(key)
}

// registerRoutines adds the routine pages (#1405): setup and reports for
// owners and admins, rounds for whoever is on shift.
func registerRoutines(mux handlers.Router, h http.Handler) {
	for _, p := range []string{
		"GET /routines", "GET /routines/report", "GET /routines/workload", "GET /routines/results", "GET /routines/week", "GET /routines/own.csv", "GET /routines/{id}/edit", "POST /routines/site",
		"POST /routines/settings", "POST /routines/stage", "POST /routines/import",
		"GET /routines/template",
		"POST /routines/approve", "POST /routines/discard", "POST /routines/estimates",
		"POST /routines/{id}/edit", "POST /routines/{id}/status",
		"GET /rounds/{id}", "GET /rounds/{id}/photo",
		"POST /rounds/{id}/done", "POST /rounds/{id}/check", "POST /rounds/report",
	} {
		mux.Handle(p, h)
	}
}

func newProductImports(pool *pgxpool.Pool) *services.ProductImports {
	repos := repository.New(pool)
	return services.NewProductImports(repository.NewProductImportRepository(repos), services.NewProductService(repository.NewProductRepository(repos)))
}
