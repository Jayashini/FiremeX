// Command server runs the FiremeX Cloud Licensing HTTP service.
package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/firemex/cloud/internal/api"
	"github.com/firemex/cloud/internal/config"
	"github.com/firemex/cloud/internal/licensing"
	"github.com/firemex/cloud/internal/store"
)

func main() {
	if err := config.LoadDotEnv(".env"); err != nil {
		log.Printf("cloud: warning reading .env: %v", err)
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("cloud: invalid configuration: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	privKey, err := loadOrCreateSigningKey(cfg)
	if err != nil {
		log.Fatalf("cloud: failed to initialize signing key: %v", err)
	}
	signer, err := licensing.NewSigner(cfg.SigningKID, privKey)
	if err != nil {
		log.Fatalf("cloud: failed to build signer: %v", err)
	}

	var (
		licStore licensing.Store
		cleanup  func()
	)
	switch cfg.StorageMode {
	case "postgres":
		pgStore, err := store.NewPostgresStore(ctx, cfg.DatabaseDSN)
		if err != nil {
			log.Fatalf("cloud: postgres startup failed: %v", err)
		}
		licStore = pgStore
		cleanup = pgStore.Close
		log.Println("cloud: connected to PostgreSQL licensing store")
	default:
		licStore = licensing.NewMemoryStore()
		cleanup = func() {}
		log.Println("cloud: WARNING - running with in-memory store (development mode only)")
	}
	defer cleanup()

	ring, err := buildVerificationKeyRing(ctx, licStore, signer)
	if err != nil {
		log.Fatalf("cloud: failed to initialize verification key ring: %v", err)
	}

	issuer, err := licensing.NewIssuer(
		ctx,
		licStore,
		signer,
		ring,
		licensing.WithRefreshInterval(cfg.RefreshInterval),
	)
	if err != nil {
		log.Fatalf("cloud: failed to initialize license issuer: %v", err)
	}

	pubB64, _ := licensing.EncodePublicKey(signer.PublicKey())
	log.Printf("cloud: active signing key kid=%s public_key=%s", signer.KID(), pubB64)
	if cfg.AdminToken == "" {
		log.Println("cloud: WARNING - CLOUD_ADMIN_TOKEN is unset; /v1/admin/* endpoints are disabled")
	}

	srv := api.NewServer(issuer, api.ServerOptions{
		AdminToken:        cfg.AdminToken,
		ActivatePerMin:    cfg.ActivateRatePerMin,
		RefreshPerMin:     cfg.RefreshRatePerMin,
		TrustProxyHeaders: cfg.TrustProxyHeaders,
		CORSOrigins:       cfg.CORSOrigins,
	})

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("cloud: listening on http://localhost:%s (env=%s, storage=%s)", cfg.Port, cfg.Env, cfg.StorageMode)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		log.Println("cloud: shutting down gracefully...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("cloud: graceful shutdown error: %v", err)
		}
	case err := <-errCh:
		if err != nil {
			log.Fatalf("cloud: server error: %v", err)
		}
	}
}

func loadOrCreateSigningKey(cfg config.Config) (ed25519.PrivateKey, error) {
	if raw, err := os.ReadFile(cfg.SigningPrivateKeyPath); err == nil {
		return licensing.DecodePrivateKeyPEM(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if cfg.Env == "production" {
		return nil, errors.New("signing private key file missing in production; refusing to auto-generate")
	}

	_, priv, err := licensing.GenerateSigningKeyPair()
	if err != nil {
		return nil, err
	}
	pemBytes, err := licensing.EncodePrivateKeyPEM(priv)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(cfg.SigningPrivateKeyPath), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(cfg.SigningPrivateKeyPath, pemBytes, 0o600); err != nil {
		return nil, err
	}
	log.Printf("cloud: generated new development Ed25519 signing key at %s", cfg.SigningPrivateKeyPath)
	return priv, nil
}

func buildVerificationKeyRing(ctx context.Context, st licensing.Store, active *licensing.Signer) (*licensing.KeyRing, error) {
	keys := map[string]ed25519.PublicKey{
		active.KID(): active.PublicKey(),
	}
	records, err := st.ListPublicKeys(ctx)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if rec.Status == "revoked" {
			continue
		}
		pub, err := licensing.DecodePublicKey(rec.PublicKey)
		if err != nil {
			continue
		}
		keys[rec.KID] = pub
	}
	return licensing.NewKeyRing(keys)
}
