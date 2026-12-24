package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunOperationalCommandVersion(t *testing.T) {
	oldVersion := Version
	Version = "v9.8.7"
	t.Cleanup(func() { Version = oldVersion })

	for _, command := range []string{"--version", "version"} {
		t.Run(command, func(t *testing.T) {
			var out bytes.Buffer
			handled, err := runOperationalCommand([]string{command}, &out)
			if err != nil || !handled {
				t.Fatalf("runOperationalCommand(%q) = handled %v, err %v", command, handled, err)
			}
			if got := out.String(); got != "kiro-discord-bot v9.8.7\n" {
				t.Fatalf("version output = %q", got)
			}
		})
	}
}

func TestRunOperationalCommandRejectsUnexpectedArguments(t *testing.T) {
	for _, args := range [][]string{
		{"--version", "extra"},
		{"preflight", "extra"},
		{"deployment-drain-check", "one", "two"},
	} {
		handled, err := runOperationalCommand(args, &bytes.Buffer{})
		if !handled || err == nil {
			t.Fatalf("runOperationalCommand(%v) = handled %v, err %v", args, handled, err)
		}
	}
}

func TestRunOperationalCommandLeavesRuntimeCommandsUnhandled(t *testing.T) {
	handled, err := runOperationalCommand([]string{"mcp-proxy"}, &bytes.Buffer{})
	if handled || err != nil {
		t.Fatalf("mcp-proxy = handled %v, err %v", handled, err)
	}
}

func TestCheckDeploymentDrain(t *testing.T) {
	if err := checkDeploymentDrain(""); err == nil {
		t.Fatal("empty DATA_DIR passed")
	}

	dataDir := t.TempDir()
	if err := checkDeploymentDrain(dataDir); err != nil {
		t.Fatalf("missing journal: %v", err)
	}

	journal := filepath.Join(dataDir, ".active-jobs.json")
	if err := os.WriteFile(journal, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkDeploymentDrain(dataDir); err != nil {
		t.Fatalf("empty journal: %v", err)
	}

	if err := os.WriteFile(journal, []byte(`{"jobs":[{"id":"active"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkDeploymentDrain(dataDir); !errors.Is(err, errDeploymentNotDrained) {
		t.Fatalf("non-empty journal error = %v", err)
	}
}

func TestCheckDeploymentDrainRejectsNonFileState(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, ".active-jobs.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkDeploymentDrain(dataDir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory journal error = %v", err)
	}
}

func TestRunOperationalCommandDeploymentDrainUsesEnvironment(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DATA_DIR", dataDir)
	var out bytes.Buffer
	handled, err := runOperationalCommand([]string{"deployment-drain-check"}, &out)
	if err != nil || !handled {
		t.Fatalf("drain command = handled %v, err %v", handled, err)
	}
	if !strings.Contains(out.String(), "drain check passed") {
		t.Fatalf("drain output = %q", out.String())
	}
}
