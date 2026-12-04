package feishu

import (
	"strings"
	"testing"
)

func TestAdaptMarkdown(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
		not  []string
	}{
		{"rule", "a\n---\nb", []string{"a\n\n<hr>\n\nb"}, nil},
		{"heading", "##Title", []string{"## Title"}, nil},
		{"task list", "- [x] done\n- [ ] todo", []string{"- ☑ done", "- ☐ todo"}, nil},
		{"fence keeps rule", "```go\n---\n```", []string{"---"}, []string{"<hr>"}},
		{"unclosed fence", "```go\nfmt.Println", []string{"```"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := adaptMarkdown(tc.in)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("adaptMarkdown(%q) = %q, want %q", tc.in, got, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Fatalf("adaptMarkdown(%q) = %q, must not contain %q", tc.in, got, not)
				}
			}
		})
	}
}
