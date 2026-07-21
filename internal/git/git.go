package git

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloud-slides/internal/db"
)

// SyncManager manages background cloning and pulling of git repositories
type SyncManager struct {
	client  *db.Client
	dataDir string
}

func NewSyncManager(client *db.Client, dataDir string) *SyncManager {
	return &SyncManager{
		client:  client,
		dataDir: dataDir,
	}
}

// SyncSource clones or pulls a git repository and updates the slide deck in the DB
func (m *SyncManager) SyncSource(ctx context.Context, s db.GitSource) error {
	repoDir := filepath.Join(m.dataDir, "repos", s.ID)

	// Ensure the parent directory exists
	if err := os.MkdirAll(filepath.Dir(repoDir), 0755); err != nil {
		return fmt.Errorf("failed to create repos directory: %w", err)
	}

	var cmd *exec.Cmd
	if _, err := os.Stat(repoDir); os.IsNotExist(err) {
		// Clone
		cmd = exec.CommandContext(ctx, "git", "clone", "-b", s.Branch, "--depth", "1", s.RepoURL, repoDir)
	} else {
		// Pull
		cmd = exec.CommandContext(ctx, "git", "-C", repoDir, "pull", "origin", s.Branch)
	}

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git command failed: %s: %w", string(out), err)
	}

	// Find the slides file
	targetFile := filepath.Join(repoDir, s.FilePath)
	contentBytes, err := os.ReadFile(targetFile)
	if err != nil {
		return fmt.Errorf("failed to read slides file %s: %w", s.FilePath, err)
	}

	content := string(contentBytes)
	title := s.FilePath
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			title = strings.TrimPrefix(trimmed, "# ")
			break
		}
	}

	// Update DB
	err = m.client.UpdatePresentationFromGit(s.UserID, title, content, s.ID)
	if err != nil {
		return fmt.Errorf("failed to update presentation in db: %w", err)
	}

	// Update last synced time
	err = m.client.UpdateGitSourceLastSynced(s.ID)
	if err != nil {
		return fmt.Errorf("failed to update last synced: %w", err)
	}

	log.Printf("Successfully synced repo %s file %s", s.RepoURL, s.FilePath)
	return nil
}

// RunSyncLoop starts a periodic background worker to sync git repos
func (m *SyncManager) RunSyncLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Run initially
	m.syncAll(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.syncAll(ctx)
		}
	}
}

func (m *SyncManager) syncAll(ctx context.Context) {
	sources, err := m.client.GetAllGitSources()
	if err != nil {
		log.Printf("Error getting git sources for sync: %v", err)
		return
	}

	for _, s := range sources {
		if !s.AutoSync {
			continue
		}
		go func(src db.GitSource) {
			// Limit sync time per repo to 1 minute
			syncCtx, cancel := context.WithTimeout(ctx, 1*time.Minute)
			defer cancel()

			if err := m.SyncSource(syncCtx, src); err != nil {
				log.Printf("Failed to sync git source %s: %v", src.ID, err)
			}
		}(s)
	}
}
