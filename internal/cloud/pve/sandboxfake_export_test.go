//go:build integration

package pve

import (
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// SandboxFake is sandboxFake for the tests in package pve_test, which may use the packages above this one.
type SandboxFake struct {
	*Service
	f *sandboxFake
}

func NewSandboxFake(t *testing.T) *SandboxFake {
	f, s := newSandboxFake(t)
	return &SandboxFake{Service: s, f: f}
}

// Before runs fn ahead of every call, with nothing locked: fn may call Proxmox itself. Set it before the first call.
func (s *SandboxFake) Before(fn func(method, path string)) { s.f.before = fn }

// AddWorker adds a machine of the sandbox pool on the platform network.
func (s *SandboxFake) AddWorker(vmid int, name, mac string) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.addVM(vmid, name, SandboxPool, "virtio="+mac+",bridge=vmbr0,tag=140")
}

// Groups are the security groups a machine refers to.
func (s *SandboxFake) Groups(vmid int) (out []string) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	for _, r := range s.f.vms[vmid].rules {
		out = append(out, r.Action)
	}
	return out
}

// Sweep takes a group away with its two sets, as the timed sync does once no machine refers to it.
func (s *SandboxFake) Sweep(group string) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	delete(s.f.groups, group)
	delete(s.f.sets, group+"-n")
	delete(s.f.sets, group+"-o")
}

// NewPG is a throwaway PostgreSQL.
func NewPG(t *testing.T) *pgdoc.DB { return holderPG(t) }
