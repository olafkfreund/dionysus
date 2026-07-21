package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cloud-slides/internal/db"
	"github.com/cloud-slides/internal/git"
	"github.com/cloud-slides/internal/ssh"
	"github.com/cloud-slides/internal/web"
)

func main() {
	// 1. Parse configuration flags
	dbPath := flag.String("db", "data/cloud-slides.db", "Path to SQLite database file")
	dataDir := flag.String("data-dir", "data", "Directory to store synced repos and keys")
	httpAddr := flag.String("http", ":8080", "Address to listen for HTTP traffic")
	sshAddr := flag.String("ssh", ":2222", "Address to listen for SSH traffic")
	flag.Parse()

	log.Println("Starting Cloud-Slides server...")

	// 2. Ensure data directory exists
	if err := os.MkdirAll(*dataDir, 0755); err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}

	// 3. Generate SSH host key if it doesn't exist
	sshKeyPath := filepath.Join(*dataDir, "ssh_host_key")
	if err := ensureSSHHostKey(sshKeyPath); err != nil {
		log.Fatalf("Failed to initialize SSH host key: %v", err)
	}

	// 4. Initialize Database Client
	dbClient, err := db.NewClient(*dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer dbClient.Close()

	// 5. Initialize Git sync manager
	syncMgr := git.NewSyncManager(dbClient, *dataDir)

	// Context for background processes
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start background Git sync loop (running every 5 minutes)
	go syncMgr.RunSyncLoop(ctx, 5*time.Minute)

	// 6. Initialize SSH Server
	sshServer, err := ssh.NewServer(*sshAddr, sshKeyPath, dbClient)
	if err != nil {
		log.Fatalf("Failed to initialize SSH server: %v", err)
	}

	// Start SSH Server in a goroutine
	go func() {
		if err := sshServer.Start(); err != nil {
			log.Printf("SSH server stopped: %v", err)
		}
	}()

	// 7. Load OAuth Environment Variables (if set)
	githubClientID := os.Getenv("GITHUB_CLIENT_ID")
	githubClientSecret := os.Getenv("GITHUB_CLIENT_SECRET")
	githubRedirectURL := os.Getenv("GITHUB_REDIRECT_URL")
	if githubClientID == "" {
		log.Println("Note: GITHUB_CLIENT_ID is not configured. OAuth logins will be disabled. Use Staff Demo login.")
	}

	// 8. Initialize and start HTTP Web Server
	webServer := web.NewServer(*httpAddr, dbClient, syncMgr, githubClientID, githubClientSecret, githubRedirectURL)
	go func() {
		if err := webServer.Start(); err != nil {
			log.Printf("HTTP server stopped: %v", err)
		}
	}()

	// 9. Watch for OS interruption signals for graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigChan
	log.Printf("Received signal %v, shutting down...", sig)

	// Clean up
	cancel() // stops git sync loop
	_ = sshServer.Close()
	log.Println("Shutdown complete. Goodbye!")
}

// ensureSSHHostKey generates an Ed25519 private key in PEM format if it doesn't already exist
func ensureSSHHostKey(path string) error {
	_, err := os.Stat(path)
	if !os.IsNotExist(err) {
		return nil // Key already exists
	}

	log.Printf("SSH host key not found, generating a new Ed25519 key at %s...", path)

	// Generate key pair
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}

	// Marshal private key to PKCS8 PEM format
	privBytes, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}

	pemBlock := &pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: privBytes,
	}

	// Write key to file
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer file.Close()

	if err := pem.Encode(file, pemBlock); err != nil {
		return err
	}

	return nil
}
