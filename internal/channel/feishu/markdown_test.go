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
		{"image becomes link", "![示例](https://example.com/pic.png)", []string{"🖼 [示例](https://example.com/pic.png)"}, []string{"![示例]"}},
		{"image without alt", "![](https://example.com/pic.png)", []string{"🖼 [图片](https://example.com/pic.png)"}, nil},
		{"image in code span", "`![示例](https://example.com/pic.png)`", []string{"`![示例](https://example.com/pic.png)`"}, nil},
		{"image in fence", "```\n![示例](https://example.com/pic.png)\n```", []string{"![示例](https://example.com/pic.png)"}, nil},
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
