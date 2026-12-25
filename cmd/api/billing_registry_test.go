package main

import (
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
)

// Each provider is registered under the row type it bills, and function and registry rows are billed: without its
// provider the charge skips every row of a type, and what it stands for costs nothing.
func TestBillingRegistry(t *testing.T) {
	reg := billingRegistry(nil)
	for typ, p := range reg {
		if p.Type() != typ {
			t.Errorf("%s is registered under %s", p.Type(), typ)
		}
	}
	if _, ok := reg[cloud.TypeFunction].(*billingresource.FunctionProvider); !ok {
		t.Errorf("no function provider for %s rows: %v", cloud.TypeFunction, reg[cloud.TypeFunction])
	}
	if _, ok := reg[cloud.TypeRegistry].(*billingresource.RegistryProvider); !ok {
		t.Errorf("no container registry provider for %s rows: %v", cloud.TypeRegistry, reg[cloud.TypeRegistry])
	}
}
