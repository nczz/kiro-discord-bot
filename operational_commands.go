package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var errDeploymentNotDrained = errors.New("deployment blocked: accepted agent jobs are still queued or active")

// runOperationalCommand handles release and deployment commands that must not
// start a Discord Gateway runtime.
func runOperationalCommand(args []string, stdout io.Writer) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}

	switch args[0] {
	case "--version", "version":
		if len(args) != 1 {
			return true, errors.New("usage: kiro-discord-bot --version")
		}
		_, err := fmt.Fprintf(stdout, "kiro-discord-bot %s\n", Version)
		return true, err
	case "preflight":
		if len(args) != 1 {
			return true, errors.New("usage: kiro-discord-bot preflight")
		}
		if err := runPreflightChecks(loadConfig()); err != nil {
			return true, fmt.Errorf("preflight failed: %w", err)
		}
		_, err := fmt.Fprintln(stdout, "preflight passed")
		return true, err
	case "deployment-drain-check":
		if len(args) > 2 {
			return true, errors.New("usage: kiro-discord-bot deployment-drain-check [data-dir]")
		}
		dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
		if len(args) == 2 {
			dataDir = strings.TrimSpace(args[1])
		}
		if err := checkDeploymentDrain(dataDir); err != nil {
			return true, err
		}
		_, err := fmt.Fprintln(stdout, "deployment drain check passed: no accepted agent jobs are pending")
		return true, err
	default:
		return false, nil
	}
}

func checkDeploymentDrain(dataDir string) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("DATA_DIR is required; source the service environment or pass the data directory")
	}

	info, err := os.Stat(filepath.Join(dataDir, ".active-jobs.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("deployment blocked: active-job state could not be inspected")
	}
	if !info.Mode().IsRegular() {
		return errors.New("deployment blocked: active-job state is not a regular file")
	}
	if info.Size() > 0 {
		return errDeploymentNotDrained
	}
	return nil
}
