// Package render holds transport-neutral presentation helpers shared by the
// service and the IM channels.
package render

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

var toolLabels = map[string]string{
	"bash":                 "运行命令",
	"bashoutput":           "命令输出",
	"edit":                 "修改文件",
	"glob":                 "查找文件",
	"glob_search":          "查找文件",
	"grep":                 "搜索内容",
	"grep_search":          "搜索内容",
	"killbash":             "终止命令",
	"list":                 "列出目录",
	"list_files":           "列出目录",
	"ls":                   "列出目录",
	"match_files":          "查找文件",
	"multiedit":            "修改文件",
	"patch":                "修改文件",
	"askuserquestion":      "提问",
	"enterplanmode":        "进入计划模式",
	"exitplanmode":         "退出计划模式",
	"notebookedit":         "编辑笔记本",
	"question":             "提问",
	"read":                 "读取文件",
	"read_file":            "读取文件",
	"replace_file_content": "修改文件",
	"run_command":          "运行命令",
	"shell":                "运行命令",
	"skill":                "加载技能",
	"task":                 "子任务",
	"todowrite":            "更新待办",
	"todoread":             "查看待办",
	"webfetch":             "抓取网页",
	"websearch":            "网页搜索",
	"write":                "写入文件",
	"write_file":           "写入文件",
}

// ToolLabel returns a short Chinese label for a tool name. Unknown tools keep
// their original name so new OpenCode tools remain visible.
func ToolLabel(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if label, ok := toolLabels[key]; ok {
		return label
	}
	if key == "" {
		return "工具"
	}
	return strings.TrimSpace(name)
}

// ToolIcon is the status marker used by both card and HTML layouts.
func ToolIcon(status domain.ToolStatus) string {
	switch status {
	case domain.ToolDone:
		return "✅"
	case domain.ToolFailed:
		return "❌"
	case domain.ToolWaiting:
		return "🔐"
	case domain.ToolDenied:
		return "🚫"
	default:
		return "⏳"
	}
}

// ToolSummary extracts the most useful argument from an OpenCode tool input.
// OpenCode sends JSON objects for most tools; a plain string is passed through.
func ToolSummary(name, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err == nil && len(obj) > 0 {
		if strings.EqualFold(name, "todowrite") {
			if value, ok := obj["todos"].([]any); ok {
				return fmt.Sprintf("更新 %d 项待办", len(value))
			}
		}
		for _, key := range summaryKeys(name) {
			if value, ok := obj[key]; ok {
				if text := formatValue(value); text != "" {
					return clip(clean(text), 120)
				}
			}
		}
		keys := make([]string, 0, len(obj))
		for key := range obj {
			if strings.HasPrefix(key, "_") {
				continue
			}
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if text := formatValue(obj[key]); text != "" {
				return clip(clean(text), 120)
			}
		}
	}
	return clip(clean(raw), 120)
}

func summaryKeys(name string) []string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash", "shell", "run_command":
		return []string{"command", "cmd"}
	case "read", "read_file", "display_file":
		return []string{"filePath", "file_path", "path"}
	case "write", "write_file":
		return []string{"filePath", "file_path", "path"}
	case "edit", "patch", "multiedit", "replace_file_content":
		return []string{"filePath", "file_path", "path"}
	case "grep", "grep_search":
		return []string{"pattern", "query"}
	case "glob", "glob_search", "match_files":
		return []string{"pattern"}
	case "list", "list_files", "ls":
		return []string{"path"}
	case "webfetch":
		return []string{"url"}
	case "websearch":
		return []string{"query"}
	case "task":
		return []string{"description", "prompt"}
	case "question", "askuserquestion":
		return []string{"question", "questions", "header"}
	case "exitplanmode":
		return []string{"plan", "planFilePath"}
	case "todowrite":
		return []string{"todos"}
	default:
		return nil
	}
}

func formatValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	case []any, map[string]any:
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(raw)
	default:
		return ""
	}
}

func clean(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	return strings.Join(strings.Fields(s), " ")
}

func clip(s string, limit int) string {
	if limit <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}
