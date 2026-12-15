package claudecode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

// sessionFile locates the transcript Claude Code writes for a session. Claude
// stores transcripts under <config>/projects/<project-slug>/<session-id>.jsonl;
// the slug depends on the working directory, so a glob by session ID avoids
// reproducing its escaping rules.
func sessionFile(sessionID string) string {
	if !safeSessionID(sessionID) {
		return ""
	}
	cfgDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if cfgDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		cfgDir = filepath.Join(home, ".claude")
	}
	matches, err := filepath.Glob(filepath.Join(cfgDir, "projects", "*", sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	if len(matches) == 1 {
		return matches[0]
	}
	var best string
	var bestMod int64
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if mod := info.ModTime().UnixNano(); best == "" || mod > bestMod {
			best, bestMod = path, mod
		}
	}
	return best
}

func safeSessionID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

type costStateRecord struct {
	Type         string                `json:"type"`
	TotalCostUSD float64               `json:"totalCostUSD"`
	ModelUsage   map[string]modelUsage `json:"modelUsage"`
}

// readSessionUsage extracts the cumulative usage from the last cost-state
// record in a transcript. Claude Code writes cost-state after each turn with
// the session's running total, which makes it the right baseline when the
// workbench resumes a session after a restart.
func readSessionUsage(path string, pricing map[string]ModelPricing) (agent.SessionUsage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return agent.SessionUsage{}, false
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	var last *costStateRecord
	for {
		line, err := reader.ReadBytes('\n')
		if bytes.Contains(line, []byte("cost-state")) {
			var rec costStateRecord
			if json.Unmarshal(bytes.TrimSpace(line), &rec) == nil && rec.Type == "cost-state" {
				copied := rec
				last = &copied
			}
		}
		if err != nil {
			break
		}
	}
	if last == nil {
		return agent.SessionUsage{}, false
	}

	usage := agent.SessionUsage{Cost: costFromModelUsage(last.ModelUsage, last.TotalCostUSD, pricing)}
	var bestModel string
	var bestWeight int64
	for model, mu := range last.ModelUsage {
		tokens := agent.TokenUsage{
			Input:  mu.InputTokens,
			Output: mu.OutputTokens,
			Cache: agent.CacheUsage{
				Read:  mu.CacheReadInputTokens,
				Write: mu.CacheCreationInputTokens,
			},
		}
		usage.Tokens = addTokens(usage.Tokens, tokens)
		weight := tokens.Input + tokens.Cache.Read + tokens.Cache.Write
		if weight >= bestWeight {
			bestWeight = weight
			bestModel = model
		}
	}
	if bestModel != "" {
		usage.Model = agent.ModelRef{ProviderID: providerID, ID: bestModel}
	}
	return usage, true
}

func addTokens(a, b agent.TokenUsage) agent.TokenUsage {
	return agent.TokenUsage{
		Input:     a.Input + b.Input,
		Output:    a.Output + b.Output,
		Reasoning: a.Reasoning + b.Reasoning,
		Cache: agent.CacheUsage{
			Read:  a.Cache.Read + b.Cache.Read,
			Write: a.Cache.Write + b.Cache.Write,
		},
	}
}

// tokensFromModelUsage sums the cumulative per-model token counters Claude
// reports in a result line or cost-state record.
func tokensFromModelUsage(usage map[string]modelUsage) agent.TokenUsage {
	var total agent.TokenUsage
	for _, mu := range usage {
		total = addTokens(total, agent.TokenUsage{
			Input:  mu.InputTokens,
			Output: mu.OutputTokens,
			Cache: agent.CacheUsage{
				Read:  mu.CacheReadInputTokens,
				Write: mu.CacheCreationInputTokens,
			},
		})
	}
	return total
}

// transcriptCWD reads the working directory recorded on early transcript
// entries. Compaction after a restart uses it as the CLI working directory
// even though the adapter no longer has the session in memory.
func transcriptCWD(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64*1024)
	for i := 0; i < 64; i++ {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var rec struct {
				CWD string `json:"cwd"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &rec) == nil && rec.CWD != "" {
				return rec.CWD
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}
