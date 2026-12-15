package github

import (
	"testing"
)

func TestAPIBase(t *testing.T) {
	if got := APIBase("https://github.com/"); got != "https://api.github.com" {
		t.Errorf("github.com: %s", got)
	}
	if got := APIBase("https://github.example.com"); got != "https://github.example.com/api/v3" {
		t.Errorf("enterprise: %s", got)
	}
}
