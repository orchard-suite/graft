package desk

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
)

// Serve runs Graft's background work until the context ends: the shared
// host's line, each sandbox's record sent to the catalog, the templates
// kept and tested, spare sandboxes kept ready, sandboxes nothing holds
// ended, and captured context dropped when it is old.
func (d *Desk) Serve(ctx context.Context) {
	work, wait, tools, tidy := time.NewTicker(3*time.Second), time.NewTicker(30*time.Second), time.NewTicker(5*time.Minute), time.NewTicker(time.Hour)
	defer work.Stop()
	defer wait.Stop()
	defer tools.Stop()
	defer tidy.Stop()
	if reg, err := otel.Meter("graft").RegisterCallback(d.countRecords, recordsWaiting); err == nil {
		defer func() { _ = reg.Unregister() }()
	}
	// A Graft that stopped before its sessions did may have left their
	// sandboxes standing: the one that leads now ends them (GRF-1004).
	d.EndStrays(ctx)
	d.keepSpares(ctx)
	d.keepTemplatesAside(ctx)
	d.dropOldRecords(ctx)
	// The leader alone holds the hub's shared line: one line per hub.
	shared := make(chan struct{})
	go func() {
		defer close(shared)
		d.HostShared(ctx)
	}()
	defer func() { <-shared }()
	// A worker's session shuts its sandbox as it ends: Serve returns only
	// once each has (GRF-1004).
	defer d.workers.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-work.C:
			d.TestAsked(ctx)
		case <-wait.C:
			d.KeepRecords(ctx)
			d.keepSpares(ctx)
			if !d.announced.Load() {
				d.announce(ctx)
			}
		case <-tools.C:
			d.EndStrays(ctx)
			d.keepTemplatesAside(ctx)
		case <-tidy.C:
			d.dropOldRecords(ctx)
		}
	}
}

// keepTemplatesAside keeps the templates beside the main loop: a test
// whose sandbox is slow to start holds up nothing else (GRF-6010). A pass
// still running when the next is due lets the next go.
func (d *Desk) keepTemplatesAside(ctx context.Context) {
	if !d.keeping.CompareAndSwap(false, true) {
		return
	}
	d.workers.Add(1)
	go func() {
		defer d.workers.Done()
		defer d.keeping.Store(false)
		d.KeepTemplates(ctx)
	}()
}
