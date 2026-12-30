package channel

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nczz/kiro-discord-bot/acp"
	L "github.com/nczz/kiro-discord-bot/locale"
)

func fakeKiroCLI(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kiro-cli")
	script := `#!/bin/sh
if [ "$1" = "chat" ] && [ "$2" = "--list-models" ] && [ "$3" = "-f" ] && [ "$4" = "json" ]; then
  printf '%s\n' '{"default_model":"model-b","models":[{"model_name":"Model A","model_id":"model-a","description":"Alpha","rate_multiplier":1,"rate_unit":"x"},{"model_name":"Model B","model_id":"model-b","description":"Beta","rate_multiplier":2,"rate_unit":"x"}]}'
  exit 0
fi
echo "unexpected args: $*" >&2
exit 2
`
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}
	return path
}

func TestValidateModelIDUsesCLIModels(t *testing.T) {
	m := NewManager(ManagerConfig{KiroCLIPath: fakeKiroCLI(t)})

	if err := m.validateModelID("model-a"); err != nil {
		t.Fatalf("validate existing model: %v", err)
	}
	err := m.validateModelID("missing")
	if err == nil {
		t.Fatal("expected missing model to fail")
	}
	if !strings.Contains(err.Error(), "model-a") || !strings.Contains(err.Error(), "model-b") {
		t.Fatalf("error should include available models, got %v", err)
	}
}

func TestListModelsMarksCLIDefault(t *testing.T) {
	m := NewManager(ManagerConfig{KiroCLIPath: fakeKiroCLI(t)})

	got, err := m.ListModels("")
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if !strings.Contains(got, "▸ `model-b`") {
		t.Fatalf("expected default model-b to be marked, got:\n%s", got)
	}
	if strings.Contains(got, "▸ `model-a`") {
		t.Fatalf("did not expect model-a to be marked, got:\n%s", got)
	}
}

func TestChannelModelCatalogPreservesKiroMetadataAndDefault(t *testing.T) {
	m := NewManager(ManagerConfig{KiroCLIPath: fakeKiroCLI(t)})

	catalog, err := m.ChannelModelCatalog("")
	if err != nil {
		t.Fatalf("ChannelModelCatalog: %v", err)
	}
	if catalog.Engine != acp.DialectKiro.String() || catalog.Source != ModelCatalogSourceKiroCLI {
		t.Fatalf("catalog identity = %+v", catalog)
	}
	if catalog.CurrentID != "model-b" || catalog.DefaultID != "model-b" {
		t.Fatalf("catalog current/default = %q/%q", catalog.CurrentID, catalog.DefaultID)
	}
	if len(catalog.Models) != 2 || catalog.Models[0].ID != "model-a" {
		t.Fatalf("catalog models = %+v", catalog.Models)
	}
	if catalog.Models[0].RateMultiplier != 1 || catalog.Models[0].RateUnit != "x" || catalog.Models[0].Group != "other" {
		t.Fatalf("catalog metadata = %+v", catalog.Models[0])
	}
}

func TestModelCatalogGroupKeepsOmpProviderRoute(t *testing.T) {
	cases := map[string]string{
		"openai-codex/gpt-5.5": "provider:openai-codex",
		"kiro/auto":            "provider:kiro",
		"custom-model":         "provider:other",
	}
	for modelID, want := range cases {
		if got := modelCatalogGroup(acp.DialectOmp, modelID); got != want {
			t.Fatalf("modelCatalogGroup(%q) = %q, want %q", modelID, got, want)
		}
	}
}

func TestSwitchModelRejectsQueuedWorkBeforeCatalogProbe(t *testing.T) {
	m := NewManager(ManagerConfig{KiroCLIPath: filepath.Join(t.TempDir(), "missing-kiro-cli")})
	m.workers["ch1"] = &Worker{queuedJobs: 1}

	restarted, err := m.SwitchModel("ch1", "model-a")
	if !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("SwitchModel error = %v, want ErrSessionBusy", err)
	}
	if restarted {
		t.Fatal("busy model switch must not report a restart")
	}
}

func TestResetThreadAgentWithModelRejectsQueuedWork(t *testing.T) {
	m := NewManager(ManagerConfig{})
	m.threadAgents["thread"] = &threadAgentEntry{
		parentChannelID: "parent",
		threadID:        "thread",
		worker:          &Worker{queuedJobs: 1},
	}

	if err := m.ResetThreadAgentWithModel("thread", "model-a"); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("ResetThreadAgentWithModel error = %v, want ErrSessionBusy", err)
	}
}

func TestChannelModelCatalogGroupsOmpModelsByProvider(t *testing.T) {
	L.Load("en")
	t.Setenv("FAKE_ACP_SESSION_OPTIONS", "1")
	m := newEngineTestManager(t, "omp")
	m.ompPath = fakeACPBinary(t)
	m.defaultCWD = t.TempDir()

	catalog, err := m.ChannelModelCatalog("ch1")
	if err != nil {
		t.Fatalf("ChannelModelCatalog: %v", err)
	}
	if catalog.Engine != acp.DialectOmp.String() || catalog.Source != ModelCatalogSourceACPProbe {
		t.Fatalf("catalog identity = %+v", catalog)
	}
	if catalog.CurrentID != "openai-codex/gpt-5.5" || len(catalog.Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, model := range catalog.Models {
		if model.Group != "provider:openai-codex" {
			t.Fatalf("model group = %+v", model)
		}
	}
}

func TestListModelsOmpQueriesOptionsWithoutCreatingSession(t *testing.T) {
	L.Load("en")
	t.Setenv("FAKE_ACP_SESSION_OPTIONS", "1")
	m := newEngineTestManager(t, "omp")
	m.ompPath = fakeACPBinary(t)
	m.defaultCWD = t.TempDir()

	got, err := m.ListModels("ch1")
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if !strings.Contains(got, "▸ `openai-codex/gpt-5.5`") || !strings.Contains(got, "`openai-codex/gpt-5`") {
		t.Fatalf("model list = %s", got)
	}
}

func TestValidateModelForOmpChannelUsesOneShotAgent(t *testing.T) {
	L.Load("en")
	m := newEngineTestManager(t, "omp")
	m.kiroCLI = filepath.Join(t.TempDir(), "missing-kiro-cli")
	m.ompPath = fakeACPBinary(t)
	m.defaultCWD = t.TempDir()

	if err := m.validateModelForChannel("ch1", "openai-codex/gpt-5"); err != nil {
		t.Fatalf("validate omp model: %v", err)
	}
	err := m.validateModelForChannel("ch1", "missing-model")
	if err == nil {
		t.Fatal("expected missing omp model to fail")
	}
	if strings.Contains(err.Error(), "list models") {
		t.Fatalf("error shows kiro-cli fallback was used: %v", err)
	}
	if !strings.Contains(err.Error(), "openai-codex/gpt-5") {
		t.Fatalf("error = %v, want omp model catalog", err)
	}
}

func TestSwitchModelOmpInactiveUsesOneShotValidation(t *testing.T) {
	L.Load("en")
	t.Setenv("FAKE_ACP_REQUIRE_INITIAL_MODEL", "1")
	m := newEngineTestManager(t, "omp")
	m.ompPath = fakeACPBinary(t)
	m.defaultCWD = t.TempDir()

	restarted, err := m.SwitchModel("ch1", "openai-codex/gpt-5")
	if err != nil {
		t.Fatalf("SwitchModel: %v", err)
	}
	t.Cleanup(func() { m.StopAll() })
	if !restarted {
		t.Fatal("inactive omp switch should start the agent")
	}
	sess, ok := m.getChannelSession("ch1")
	if !ok || sess.Model != "openai-codex/gpt-5" {
		t.Fatalf("session = %+v, ok=%v", sess, ok)
	}
	m.mu.Lock()
	agent := m.agents["ch1"]
	m.mu.Unlock()
	if agent == nil {
		t.Fatal("agent was not started")
	}
	if got := agent.CurrentModelID(); got != "openai-codex/gpt-5" {
		t.Fatalf("agent current model = %q", got)
	}
}

func TestListThreadModelsOmpStartsOneShotAgent(t *testing.T) {
	L.Load("en")
	m := newEngineTestManager(t, "kiro")
	m.ompPath = fakeACPBinary(t)
	cwd := t.TempDir()
	m.defaultCWD = cwd
	if err := m.setChannelSession("parent", &Session{CWD: cwd, Engine: acp.DialectOmp.String()}); err != nil {
		t.Fatalf("set channel session: %v", err)
	}

	got, err := m.ListThreadModels("thread", "parent")
	if err != nil {
		t.Fatalf("ListThreadModels: %v", err)
	}
	if !strings.Contains(got, "▸ `openai-codex/gpt-5.5`") || !strings.Contains(got, "`openai-codex/gpt-5`") {
		t.Fatalf("thread model list = %s", got)
	}
}
