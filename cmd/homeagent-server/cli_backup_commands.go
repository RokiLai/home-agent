package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"homeagent/internal/backup"
	"homeagent/internal/version"
)

func resolveDefaultDataDir() string {
	if value := strings.TrimSpace(os.Getenv("HOMEAGENT_DATA_DIR")); value != "" {
		return value
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Application Support", "HomeAgent")
}

func backupCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", resolveDefaultDataDir(), "HomeAgent server data directory")
	outputPath := fs.String("output", "", "Backup archive output path (.tar.gz)")
	retain := fs.Int("retain", 0, "Number of recent backups to retain in output directory (0 disables pruning)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *retain < 0 {
		return fmt.Errorf("--retain must be >= 0")
	}

	res, err := backup.Create(backup.CreateOptions{
		DataDir:       *dataDir,
		OutputPath:    *outputPath,
		ServerVersion: version.GetServer(),
		RetainCount:   *retain,
	})
	if err != nil {
		return err
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(res)
}

func restoreCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", resolveDefaultDataDir(), "Target HomeAgent server data directory")
	inputPath := fs.String("input", "", "Backup archive path (.tar.gz)")
	dryRun := fs.Bool("dry-run", false, "Verify archive integrity and preview restore actions without modifying files")
	force := fs.Bool("force", false, "Allow overwriting existing files in data-dir")
	if err := fs.Parse(args); err != nil {
		return err
	}
	archivePath := strings.TrimSpace(*inputPath)
	if archivePath == "" && fs.NArg() > 0 {
		archivePath = strings.TrimSpace(fs.Arg(0))
	}
	if archivePath == "" {
		return fmt.Errorf("--input <archive.tar.gz> is required")
	}

	res, err := backup.Restore(backup.RestoreOptions{
		ArchivePath: archivePath,
		DataDir:     *dataDir,
		DryRun:      *dryRun,
		Force:       *force,
	})
	if err != nil {
		return err
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(res)
}
