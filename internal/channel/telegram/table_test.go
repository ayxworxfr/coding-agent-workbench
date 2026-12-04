package telegram

import (
	"reflect"
	"testing"
)

func TestSplitTableRow(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"| a | b |", []string{"a", "b"}},
		{"a | b", []string{"a", "b"}},
		{"| `a|b` | c |", []string{"`a|b`", "c"}},
		{"| a\\|b | c |", []string{"a|b", "c"}},
		{"|  | b |", []string{"", "b"}},
	}
	for _, tc := range cases {
		if got := splitTableRow(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("splitTableRow(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestParseTable(t *testing.T) {
	got := parseTable([]string{
		"| 名称 | 状态 |",
		"| :--- | ---: |",
		"| 构建 | 成功 |",
	})
	if !reflect.DeepEqual(got.header, []string{"名称", "状态"}) {
		t.Fatalf("header = %#v", got.header)
	}
	if !reflect.DeepEqual(got.rows, [][]string{{"构建", "成功"}}) {
		t.Fatalf("rows = %#v", got.rows)
	}

	noHeader := parseTable([]string{"| a | b |", "| c | d |"})
	if len(noHeader.header) != 0 || len(noHeader.rows) != 2 {
		t.Fatalf("no-header table = %#v", noHeader)
	}
}

func TestIsTableSeparator(t *testing.T) {
	yes := [][]string{{"---", ":---:", "---:"}}
	for _, cells := range yes {
		if !isTableSeparator(cells) {
			t.Fatalf("%#v should be a separator", cells)
		}
	}
	no := [][]string{{"---", "abc"}, {"--", "---"}, {}}
	for _, cells := range no {
		if isTableSeparator(cells) {
			t.Fatalf("%#v should not be a separator", cells)
		}
	}
}
