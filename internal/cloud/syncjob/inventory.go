package syncjob

import (
	"context"
	"errors"
	"net"
	"sync"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
)

// One sync invocation only: visibility failure must suppress its dependent
// destructive passes, without leaving sticky process-wide failure state.
type inventoryFailures struct {
	mu                  sync.Mutex
	providers, projects map[string]bool
}
type inventoryFailuresKey struct{}

func withInventoryFailures(ctx context.Context) context.Context {
	if _, ok := ctx.Value(inventoryFailuresKey{}).(*inventoryFailures); ok {
		return ctx
	}
	return context.WithValue(ctx, inventoryFailuresKey{}, &inventoryFailures{providers: map[string]bool{}, projects: map[string]bool{}})
}
func markInventoryFailure(ctx context.Context, serviceID, projectID string) {
	if s, ok := ctx.Value(inventoryFailuresKey{}).(*inventoryFailures); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.providers[serviceID], s.projects[projectID] = true, true
	}
}
func inventoryFailed(ctx context.Context, serviceID, projectID string) bool {
	if s, ok := ctx.Value(inventoryFailuresKey{}).(*inventoryFailures); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		return serviceID != "" && s.providers[serviceID] || projectID != "" && s.projects[projectID]
	}
	return false
}

// runAnswers holds, for one run of the services sync, which Proxmox providers answered at their first use. A dead cluster
// otherwise costs every project attached to it its own wait, and the run is over before the projects of the others.
type runAnswersKey struct{}

func withRunAnswers(ctx context.Context) context.Context {
	return context.WithValue(ctx, runAnswersKey{}, map[string]bool{})
}

// askClusters asks the Proxmox providers of p that this run has not used yet whether they answer. Run does it before a
// project's time limit starts: the wait for a dead cluster is the run's, and must not leave the project's other
// providers without time. What fails here is for syncProject to report.
func (j *Job) askClusters(ctx context.Context, p *project.Project, esCache map[string]*externalservice.ExternalService) {
	for _, id := range p.ServiceIDs() {
		es, err := j.cachedService(ctx, id, esCache)
		if err != nil || es.Type != externalservice.TypeCloud || !syncsProxmox(es) {
			continue
		}
		if ps, err := j.pveFor(es); err == nil {
			j.answers(ctx, ps, es)
		}
	}
}

// answers reports whether the provider answers in this run, by one read of /version. A run walks its projects one after
// the other, so the map needs no lock. A provider left out here is not marked by markInventoryFailure, on purpose:
// nothing was read, so no row changed, and what is computed from the rows (a project's file share exports) stays right.
func (j *Job) answers(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) bool {
	answered, ok := ctx.Value(runAnswersKey{}).(map[string]bool)
	if !ok {
		return true
	}
	if a, known := answered[es.ID]; known {
		return a
	}
	err := noAnswer(ctx, ps)
	if ctx.Err() != nil {
		return false // cut off by a limit of the caller, which says nothing about the cluster
	}
	if err != nil {
		j.log.Error("syncjob: the Proxmox cluster does not answer; left out for the rest of this run, what is stored of it stays",
			"serviceId", es.ID, "service", es.Name, "err", err)
	}
	answered[es.ID] = err == nil
	return err == nil
}

// noAnswer is why no address of the cluster answered: the connection failed or ran out of time. It is nil when one did,
// if only with a refusal: that is for the reads that follow to report. The read has the client's own limits: a connection
// to one dead address alone takes 5 seconds, so a shorter limit here would call a cluster dead whose first address is down.
func noAnswer(ctx context.Context, ps *pve.Service) error {
	_, err := ps.C.Version(ctx)
	var unreached net.Error // the HTTP client's errors are all of this kind, a refused certificate too
	if errors.As(err, &unreached) {
		return err
	}
	return nil
}
