package agent

import "testing"

func TestTokenUsageTotal(t *testing.T) {
	usage := TokenUsage{
		Input:     2000,
		Output:    400,
		Reasoning: 400,
		Cache:     CacheUsage{Read: 16000},
	}
	if got := usage.Total(); got != 18800 {
		t.Fatalf("Total() = %d, want 18800", got)
	}
}

func TestTokenUsageCacheRate(t *testing.T) {
	usage := TokenUsage{
		Input: 2000,
		Cache: CacheUsage{Read: 16000},
	}
	rate, ok := usage.CacheRate()
	if !ok || rate != 89 {
		t.Fatalf("CacheRate() = %d/%v, want 89/true", rate, ok)
	}
	if _, ok := (TokenUsage{}).CacheRate(); ok {
		t.Fatal("an empty usage should not report a cache rate")
	}
}

func TestModelRefEmpty(t *testing.T) {
	if !(ModelRef{}).Empty() {
		t.Fatal("zero ModelRef should be empty")
	}
	if (ModelRef{ID: "deepseek-flash"}).Empty() {
		t.Fatal("a model with an ID is not empty")
	}
}
