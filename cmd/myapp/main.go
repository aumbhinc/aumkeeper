package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // embed timezone data so APP_TIMEZONE works in any image

	"aumkeeper/api"
	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/config"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

func main() {

	log.Println("🔄 Starting AumKeeper server...")

	_ = godotenv.Load()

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

	renderer := render.NewRenderer(templates, false)

	// --------------------------------------------------
	// Routes + Database
	// --------------------------------------------------

	// The server starts at once with the no-database routes, so /healthz
	// answers and pages show "unavailable" messages even while Postgres is
	// down. When the database is reachable and migrated, the full routes
	// are swapped in. The app never exits because the database is down.
	app := &swapHandler{}
	app.set(buildRoutes(renderer, nil))

	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {

		// pgxpool.New does not connect yet; it only fails on a bad URL.
		pool, err := pgxpool.New(ctx, dbURL)
		if err != nil {
			log.Fatalf("❌ invalid DATABASE_URL: %v", err)
		}
		defer pool.Close()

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
		Addr:              ":" + port,
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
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

	gracefulShutdown(server, 10*time.Second)
}

// --------------------------------------------------
// Helpers
// --------------------------------------------------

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

func cacheControlMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
		next.ServeHTTP(w, r)
	})
}

// buildRoutes wires services, handlers and routes. pool may be nil: every
// page then renders its "unavailable" state and writes return 503.
func buildRoutes(renderer *render.Renderer, pool *pgxpool.Pool) *http.ServeMux {
	var staffService *services.StaffService
	var timeClockService *services.TimeClockService
	var onboardingService *services.OnboardingService
	var teamService *services.TeamService
	var customerService *services.CustomerService
	var productService *services.ProductService
	var orderService *services.OrderService
	var invoiceService *services.InvoiceService
	var reportService *services.ReportService
	var ledgerService *services.LedgerService
	var payrollService *services.PayrollService
	var complianceService *services.ComplianceService
	var settingsService *services.SettingsService

	if pool != nil {
		repos := repository.New(pool)
		staffRepo := repository.NewStaffRepository(repos)
		staffService = services.NewStaffService(staffRepo)
		customerService = services.NewCustomerService(repository.NewCustomerRepository(repos))
		productService = services.NewProductService(repository.NewProductRepository(repos))
		orderService = services.NewOrderService(repository.NewOrderRepository(repos), config.Location())
		settingsService = services.NewSettingsService(repository.NewSettingsRepository(repos))
		invoiceService = services.NewInvoiceService(repository.NewInvoiceRepository(repos), config.Location())
		invoiceService.UseTerms(settingsService.InvoiceTermsDays)
		reportService = services.NewReportService(repository.NewReportRepository(repos), config.Location())
		ledgerService = services.NewLedgerService(repository.NewLedgerRepository(repos), config.Location())
		payrollService = services.NewPayrollService(repository.NewPayrollRepository(repos), repository.NewTimeEntryRepository(repos), config.Location())
		complianceService = services.NewComplianceService(repository.NewComplianceRepository(repos), config.Location())
		timeClockService = services.NewTimeClockService(
			staffRepo,
			repository.NewTimeEntryRepository(repos),
		)
		mailer := mail.FromEnv()
		onboardingService = services.NewOnboardingService(
			repository.NewAccountRepository(repos),
			mailer,
		)
		teamService = services.NewTeamService(
			repository.NewTeamRepository(repos),
			onboardingService,
			mailer,
		)
	}

	baseURL := os.Getenv("BASE_URL")
	devMode := os.Getenv("APP_ENV") == "development"
	onboardingHandler := handlers.NewOnboardingHandler(renderer, onboardingService, baseURL, devMode)
	teamHandler := handlers.NewTeamHandler(renderer, teamService, baseURL, devMode)

	mux := http.NewServeMux()

	// Static files
	static := http.StripPrefix(
		"/static/",
		http.FileServer(http.Dir("api/static")),
	)
	mux.Handle("/static/", cacheControlMiddleware(static))

	// Health check: the process is up. It does not depend on the database,
	// so a database outage does not make Fly restart the app.
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	// Routes
	mux.Handle("/", handlers.NewHomeHandler(renderer))
	// App pages need a signed-in user with a workspace (in DB mode).
	protect := func(h http.Handler) http.Handler {
		return handlers.RequireWorkspace(onboardingService, h)
	}
	mux.Handle("/dashboard", protect(handlers.NewDashboardHandler(renderer)))
	mux.Handle("/staffs", protect(handlers.NewStaffsHandler(renderer, staffService)))
	mux.Handle("/timeclock", protect(handlers.NewTimeClockHandler(renderer, timeClockService)))
	mux.Handle("/timesheet", protect(handlers.NewTimesheetHandler(renderer, timeClockService, config.Location())))
	customersHandler := handlers.NewCustomersHandler(renderer, customerService)
	mux.Handle("/customers", protect(customersHandler))
	mux.Handle("/addcustomer", protect(customersHandler))
	mux.Handle("/products", protect(handlers.NewProductsHandler(renderer, productService)))
	mux.Handle("/addproduct", protect(handlers.NewAddProductHandler(renderer, productService)))
	ordersHandler := protect(handlers.NewOrdersHandler(renderer, orderService, customerService, productService, config.Location()))
	mux.Handle("/orders", ordersHandler)
	mux.Handle("/orders/", ordersHandler)
	mux.Handle("/addorder", ordersHandler)
	invoices := handlers.NewInvoicesHandler(renderer, invoiceService)
	invoices.Settings = settingsService
	invoicesHandler := protect(invoices)
	mux.Handle("/invoices", invoicesHandler)
	mux.Handle("/invoices/", invoicesHandler)
	mux.Handle("/executive", protect(handlers.NewExecutiveHandler(renderer, reportService)))
	ledgerHandler := protect(handlers.NewLedgerHandler(renderer, ledgerService))
	mux.Handle("/ledger", ledgerHandler)
	mux.Handle("/ledger/", ledgerHandler)
	payrollHandler := protect(handlers.NewPayrollHandler(renderer, payrollService))
	mux.Handle("/payroll", payrollHandler)
	mux.Handle("/payroll/", payrollHandler)
	mux.Handle("/compliance", protect(handlers.NewComplianceHandler(renderer, complianceService)))
	mux.Handle("/settings", protect(handlers.NewSettingsHandler(renderer, settingsService)))
	mux.Handle("/team", protect(teamHandler))
	mux.Handle("/team/", protect(teamHandler))
	mux.Handle("/invite", teamHandler)
	mux.Handle("/auth/", onboardingHandler)
	mux.Handle("/onboarding", onboardingHandler)

	if staffService != nil {
		mux.Handle("/addstaff", protect(handlers.NewAddStaffHandler(renderer, staffService)))
	} else {
		mux.HandleFunc("/addstaff", dbUnavailable)
	}

	return mux
}

func dbUnavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "30")
	http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
}

// swapHandler serves whichever router was set last; safe for concurrent use.
type swapHandler struct {
	current atomic.Pointer[http.ServeMux]
}

func (s *swapHandler) set(m *http.ServeMux) { s.current.Store(m) }

func (s *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.current.Load().ServeHTTP(w, r)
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
