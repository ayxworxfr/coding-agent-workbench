package claudecode

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSessionFileAndUsage(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	const sessionID = "a53543a1-966f-4be1-ac8c-e4500ceb89e6"
	projectDir := filepath.Join(cfgDir, "projects", "-tmp-work")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(projectDir, sessionID+".jsonl")
	content := `{"type":"user","message":{"role":"user","content":"hi"}}
{"type":"cost-state","sessionId":"` + sessionID + `","totalCostUSD":0.077165,"modelUsage":{"deepseek-flash":{"inputTokens":15328,"outputTokens":21,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ignored"}]}}
{"type":"cost-state","sessionId":"` + sessionID + `","totalCostUSD":0.086397,"modelUsage":{"deepseek-flash":{"inputTokens":15584,"outputTokens":37,"cacheReadInputTokens":15104,"cacheCreationInputTokens":2}}}
`
	if err := os.WriteFile(transcript, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := sessionFile(sessionID); got != transcript {
		t.Fatalf("sessionFile = %q, want %q", got, transcript)
	}
	usage, ok := readSessionUsage(transcript)
	if !ok {
		t.Fatal("readSessionUsage did not find a cost-state")
	}
	if usage.Cost != 0.086397 {
		t.Fatalf("cost = %v", usage.Cost)
	}
	if usage.Model.ProviderID != providerID || usage.Model.ID != "deepseek-flash" {
		t.Fatalf("model = %+v", usage.Model)
	}
	wantTokens := int64(15584 + 37 + 15104 + 2)
	if usage.Tokens.Total() != wantTokens {
		t.Fatalf("tokens = %+v, total = %d, want %d", usage.Tokens, usage.Tokens.Total(), wantTokens)
	}
}

func TestSessionFileRejectsUnsafeIDs(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, id := range []string{"", "../escape", "a/b", "a*b", `a\b`} {
		if got := sessionFile(id); got != "" {
			t.Fatalf("sessionFile(%q) = %q", id, got)
		}
	}
}

func TestReadSessionUsageWithoutCostState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readSessionUsage(path); ok {
		t.Fatal("expected no usage without a cost-state record")
	}
}
