package main

import (
	"context"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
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
	// Database
	// --------------------------------------------------

	var pool *pgxpool.Pool

	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {

		dbPool, err := pgxpool.New(ctx, dbURL)
		if err != nil {
			log.Fatalf("❌ database connection failed: %v", err)
		}

		// The database may still be starting (e.g. a stopped Fly Postgres
		// machine waking up), so retry for a while before giving up.
		if err := pingWithRetry(ctx, dbPool, 2*time.Minute); err != nil {
			log.Fatalf("❌ database ping failed: %v", err)
		}

		pool = dbPool
		defer pool.Close()

		log.Println("✅ Postgres connected")

		if err := db.Migrate(ctx, pool); err != nil {
			log.Fatalf("❌ database migration failed: %v", err)
		}
		log.Println("✅ Database schema up to date")

	} else {
		log.Println("⚠️ DATABASE_URL missing (running in local mode)")
	}

	// --------------------------------------------------
	// Repository + Service layer
	// --------------------------------------------------

	var staffService *services.StaffService
	var timeClockService *services.TimeClockService
	var onboardingService *services.OnboardingService
	var teamService *services.TeamService

	if pool != nil {
		repos := repository.New(pool)
		staffRepo := repository.NewStaffRepository(repos)
		staffService = services.NewStaffService(staffRepo)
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

		log.Println("✅ Services initialized (DB mode)")
	} else {
		log.Println("⚠️ Services initialized in MOCK mode (no DB)")
	}

	// --------------------------------------------------
	// Handler layer
	// --------------------------------------------------

	homeHandler := handlers.NewHomeHandler(renderer)
	dashboardHandler := handlers.NewDashboardHandler(renderer)
	staffsHandler := handlers.NewStaffsHandler(renderer, staffService)
	timeClockHandler := handlers.NewTimeClockHandler(renderer, timeClockService)
	timesheetHandler := handlers.NewTimesheetHandler(renderer, timeClockService, config.Location())
	onboardingHandler := handlers.NewOnboardingHandler(
		renderer,
		onboardingService,
		os.Getenv("BASE_URL"),
		os.Getenv("APP_ENV") == "development",
	)
	teamHandler := handlers.NewTeamHandler(
		renderer,
		teamService,
		os.Getenv("BASE_URL"),
		os.Getenv("APP_ENV") == "development",
	)
	if os.Getenv("BASE_URL") == "" && os.Getenv("APP_ENV") != "development" {
		log.Println("⚠️ BASE_URL not set: sign-up emails are disabled")
	}

	var addStaffHandler *handlers.AddStaffHandler
	if staffService != nil {
		addStaffHandler = handlers.NewAddStaffHandler(renderer, staffService)
	}

	// --------------------------------------------------
	// Router
	// --------------------------------------------------

	mux := http.NewServeMux()

	// Static files
	static := http.StripPrefix(
		"/static/",
		http.FileServer(http.Dir("api/static")),
	)

	mux.Handle("/static/", cacheControlMiddleware(static))

	// Health check
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	// Routes
	mux.Handle("/", homeHandler)
	// App pages need a signed-in user with a workspace (in DB mode).
	protect := func(h http.Handler) http.Handler {
		return handlers.RequireWorkspace(onboardingService, h)
	}
	mux.Handle("/dashboard", protect(dashboardHandler))
	mux.Handle("/staffs", protect(staffsHandler))
	mux.Handle("/timeclock", protect(timeClockHandler))
	mux.Handle("/timesheet", protect(timesheetHandler))
	mux.Handle("/team", protect(teamHandler))
	mux.Handle("/team/", protect(teamHandler))
	mux.Handle("/invite", teamHandler)
	mux.Handle("/auth/", onboardingHandler)
	mux.Handle("/onboarding", onboardingHandler)

	if addStaffHandler != nil {
		mux.Handle("/addstaff", protect(addStaffHandler))
	} else {
		mux.HandleFunc("/addstaff", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "DB not configured", http.StatusServiceUnavailable)
		})
	}

	// --------------------------------------------------
	// Server
	// --------------------------------------------------

	port := getPort()

	server := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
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

// pingWithRetry pings the database with exponential backoff (1s up to 10s)
// until it answers or maxWait has passed.
func pingWithRetry(ctx context.Context, pool *pgxpool.Pool, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	delay := time.Second
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().Add(delay).After(deadline) || ctx.Err() != nil {
			return err
		}
		log.Printf("⏳ database not ready (attempt %d): %v; retrying in %s", attempt, err, delay)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		if delay < 10*time.Second {
			delay *= 2
		}
	}
}
