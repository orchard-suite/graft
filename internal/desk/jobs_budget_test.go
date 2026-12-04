package desk

import (
	"context"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// budgetFire puts the goals install in the hub with budget, fires it for
// its person, and answers the request and why the gate holds it now. Each
// spend is what earlier runs spent: the template's own, and the install's.
func budgetFire(t *testing.T, budget *vantage.InstallBudget, templateSpent, installSpent float64) (*store.Request, string) {
	t.Helper()
	fx, _ := jobFixture(t)
	ctx := context.Background()
	fx.vantage.PutInstall(vantage.Install{ID: "ins_1", Template: "goals", Workspace: "sales", Mode: vantage.ModePersonal, On: true, By: "admin@example.com", Budget: budget},
		map[string]bool{"user@example.com": true})
	earlier, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-earlier"))
	if err != nil {
		t.Fatal(err)
	}
	earlier.State = store.StateDone
	if err := fx.st.Save(ctx, earlier); err != nil {
		t.Fatal(err)
	}
	for request, usd := range map[string]float64{store.TemplateRequest("goals"): templateSpent, earlier.ID: installSpent} {
		a := store.AgentRun{Request: request, Stage: store.SpendWork, Cost: store.CostReported, CostUSD: usd}
		if err := fx.st.AddAgentRun(ctx, &a); err != nil {
			t.Fatal(err)
		}
	}
	r, _, err := fx.d.Fire(ctx, fired("user@example.com", "job-ins_1-now"))
	if err != nil {
		t.Fatal(err)
	}
	why, err := fx.d.capped(ctx, r, fx.d.prog.Template("goals"))
	if err != nil {
		t.Fatal(err)
	}
	return r, why
}

// The goals template's window is 1000 dollars a day (GRF-5015).
func TestAnInstallsBudgetWindowHoldsItsJobInPlaceOfTheTemplates(t *testing.T) {
	t.Run("no install budget keeps the template's window", func(t *testing.T) {
		r, why := budgetFire(t, nil, 1500, 0)
		if r.Job.Budget != nil || !strings.Contains(why, "goals spent its budget for this window") {
			t.Fatalf("budget %+v, held %q", r.Job.Budget, why)
		}
	})
	t.Run("an install budget raises the window past the template's", func(t *testing.T) {
		r, why := budgetFire(t, &vantage.InstallBudget{Amount: 5000, Per: "7d"}, 1500, 1500)
		if why != "" || r.Job.Budget == nil || r.Job.Budget.Amount != 5000 || r.Job.Budget.Per != "7d" {
			t.Fatalf("budget %+v, held %q", r.Job.Budget, why)
		}
	})
	t.Run("the raised window holds once the install spends it", func(t *testing.T) {
		_, why := budgetFire(t, &vantage.InstallBudget{Amount: 5000, Per: "7d"}, 0, 5000)
		if !strings.Contains(why, "install ins_1 spent its budget of $5000.00 per 7d") {
			t.Fatalf("held %q", why)
		}
	})
	t.Run("an install budget lowers the window under the template's", func(t *testing.T) {
		_, why := budgetFire(t, &vantage.InstallBudget{Amount: 1, Per: "36h"}, 0, 2)
		if !strings.Contains(why, "install ins_1 spent its budget of $1.00 per 36h") {
			t.Fatalf("held %q", why)
		}
	})
	t.Run("a budget Graft cannot read is none, and the template's window holds", func(t *testing.T) {
		r, why := budgetFire(t, &vantage.InstallBudget{Amount: 5000, Per: "a week"}, 1500, 0)
		if r.Job.Budget != nil || !strings.Contains(why, "goals spent its budget for this window") {
			t.Fatalf("budget %+v, held %q", r.Job.Budget, why)
		}
	})
}
