package main

import (
	"context"
	"errors"
	"flickmate-go/internal/middleware"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"flickmate-go/internal/controllers"
	"flickmate-go/internal/repository"
	"flickmate-go/internal/routes"
	"flickmate-go/internal/services"

	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
)

func listenAddress(addr, port string) (string, error) {
	if addr != "" {
		return addr, nil
	}
	if port == "" {
		return "127.0.0.1:4100", nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("invalid PORT")
	}
	return net.JoinHostPort("0.0.0.0", strconv.Itoa(n)), nil
}

func main() {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		log.Fatal("Cannot parse .env")
	}
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}
	addr, err := listenAddress(os.Getenv("LISTEN_ADDR"), os.Getenv("PORT"))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := repository.Connect(os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal("Invalid MongoDB configuration. Include a database name in DATABASE_URL.")
	}
	if db != nil {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := db.Client().Disconnect(closeCtx); err != nil {
				log.Print("MongoDB disconnect incomplete")
			}
		}()
		if os.Getenv("INIT_INDEXES") == "true" {
			initCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = repository.Indexes(initCtx, db)
			cancel()
			if err != nil {
				log.Fatal("Failed to initialize database indexes")
			}
		}
	}
	api := &controllers.API{DB: db, Catalog: services.NewCatalog(os.Getenv("TMDB_API_KEY"))}
	env := os.Getenv
	api.Catalog.AI = services.NewGemini(env("GEMINI_API_KEY"), env("GEMINI_MODEL"))
	api.Google = controllers.NewGoogle(env("GOOGLE_CLIENT_ID"), env("GOOGLE_CLIENT_SECRET"), env("GOOGLE_REDIRECT_URI"))
	api.Stripe = controllers.Stripe{Secret: env("STRIPE_SECRET_KEY"), Signing: env("STRIPE_WEBHOOK_SECRET"), Origin: strings.TrimRight(env("PAYMENT_RETURN_ORIGIN"), "/"), Live: env("STRIPE_LIVE") == "true"}
	port, _ := strconv.Atoi(env("SMTP_PORT"))
	if port == 0 {
		port = 587
	}
	api.Delivery = controllers.Delivery{Firebase: controllers.NewFirebase(ctx, env("FIREBASE_PROJECT_ID"), env("FIREBASE_CLIENT_EMAIL"), env("FIREBASE_PRIVATE_KEY")), Port: port, SSL: env("SMTP_SECURE") == "true", Contact: env("CONTACT_RECIPIENT_EMAIL"), From: env("SMTP_FROM_EMAIL"), Host: env("SMTP_HOST"), User: env("SMTP_USER"), Password: env("SMTP_PASSWORD"), Push: env("PUSH_ENABLED") == "true", ExpoToken: env("EXPO_ACCESS_TOKEN")}
	finished := make(chan struct{})
	go func() { defer close(finished); api.RunDelivery(ctx) }()
	router, err := routes.NewWithProxies(api, os.Getenv("ALLOWED_ORIGINS"), routes.ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES")))
	if err != nil {
		log.Fatalf("Invalid TRUSTED_PROXIES: %v", err)
	}
	server := &http.Server{Addr: addr, Handler: router, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	// A registered web client can use its existing loopback redirect over adb reverse.
	// Bind only that callback, and only when the local URI was explicitly configured.
	localGoogle := api.Google != nil && api.Google.Config.RedirectURL == controllers.LocalGoogleCallback
	if localGoogle && (addr == "127.0.0.1:3000" || addr == "localhost:3000") {
		router.GET("/api/auth/callback/google", api.Wrap(api.OAuth, "database"))
	} else if localGoogle {
		listener, err := net.Listen("tcp4", "127.0.0.1:3000")
		if err != nil {
			log.Print("Google sign-in disabled. The local callback requires free port 3000.")
			api.Google = nil
		} else {
			callback := gin.New()
			callback.Use(gin.RecoveryWithWriter(io.Discard), middleware.Protect(""))
			callback.GET("/api/auth/callback/google", api.Wrap(api.OAuth, "database"))
			local := &http.Server{Handler: callback, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
			defer local.Close()
			go func() {
				if err := local.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
					log.Print("Google callback stopped")
				}
			}()
		}
	}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(drain); err != nil {
			log.Print("HTTP drain incomplete, closing remaining connections")
			if closeErr := server.Close(); closeErr != nil {
				log.Print("HTTP close incomplete")
			}
		}
		close(done)
	}()
	log.Printf("FlickMate Go API listening on %s", addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-done
	<-finished
}
