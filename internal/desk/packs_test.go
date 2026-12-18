package desk

import (
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/vantage"
)

// Annals refuses a label of 64 characters or more, so a person with
// several packs and a full stack still gets their equipping kept: each
// pack and layer is an item, and its label is a count.
func TestASessionsEquippingFitsAnnalsLabels(t *testing.T) {
	packs := []string{"applied-tech", "everyone", "developers", "person-someone-example"}
	stack := &vantage.SharedStack{Version: "v1", Parts: []vantage.StackPart{
		{Layer: "estate", Name: "estate", Version: "2"},
		{Layer: "domain", Name: "engineering", Version: "7"},
		{Layer: "person", Name: "standing", Version: "40d2a896fdc6"},
	}}
	labels := map[string]string{"template": "sprout", "packs": strings.Join(packs, ","), "layers": stack.Layers(), "stack": "v1"}
	s := equipped(labels, nil, packs, stack)

	for k, v := range s.Labels {
		if len(v) >= 64 {
			t.Fatalf("label %s is too long for Annals: %q", k, v)
		}
	}
	if s.Labels["packs"] != "4" || s.Labels["layers"] != "3" || s.Labels["template"] != "sprout" {
		t.Fatalf("the labels do not count the packs and layers: %v", s.Labels)
	}
	if len(s.Items) != 7 || s.Items[0].Kind != "pack" || s.Items[0].ID != "applied-tech" || s.Items[6].ID != "person:standing" || s.Items[6].Title != "40d2a896fdc6" {
		t.Fatalf("each pack and layer is not its own item: %v", s.Items)
	}
	if !strings.Contains(labels["packs"], ",") {
		t.Fatalf("the log's own labels were changed: %v", labels)
	}
}
