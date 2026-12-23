package signin

import (
	"slices"
	"testing"
)

func TestScopesNameTheirResource(t *testing.T) {
	got := Scopes("https://cluster.example.com/", []string{
		"Mail.Read",
		"00000000-0000-0000-0000-000000000000/user.read",
		"api://00000000-0000-0000-0000-000000000003/access_as_user",
		"https://graph.example.com/.default",
	})
	want := []string{
		"https://cluster.example.com/Mail.Read",
		"00000000-0000-0000-0000-000000000000/user.read",
		"api://00000000-0000-0000-0000-000000000003/access_as_user",
		"https://graph.example.com/.default",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("scopes: got %v, want %v", got, want)
	}
}
