/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"testing"

	"github.com/infobloxopen/universal-ddi-go-client/ipam"

	uddiv1alpha1 "github.com/IngmarVG-IB/openshiftoperator/api/v1alpha1"
	"github.com/IngmarVG-IB/openshiftoperator/internal/tags"
)

// TestDiffClearsRemovedStrings covers the optional string fields of Address, Range and
// FixedAddress. When one is removed from the spec, the patch must carry an explicit empty
// string: a nil pointer is left out of the PATCH, so Universal DDI would keep the old value
// and every later sync would send the same useless update again.
func TestDiffClearsRemovedStrings(t *testing.T) {
	set := func() *string { return strp("old value") }

	address, addressChanged := addressAdapter{}.Diff(&uddiv1alpha1.AddressSpec{}, nil, tags.Desired{},
		&ipam.Address{Hwaddr: set(), Interface: set(), Comment: set()})
	rng, rangeChanged := rangeAdapter{}.Diff(&uddiv1alpha1.RangeSpec{}, nil, tags.Desired{},
		&ipam.Range{Name: set(), Comment: set(), DhcpHost: set()})
	fixed, fixedChanged := fixedaddressAdapter{}.Diff(&uddiv1alpha1.FixedAddressSpec{}, nil, tags.Desired{},
		&ipam.FixedAddress{Name: set(), Hostname: set(), Comment: set()})
	if !addressChanged || !rangeChanged || !fixedChanged {
		t.Fatalf("changed = %v, %v, %v, want true for every kind", addressChanged, rangeChanged, fixedChanged)
	}

	for field, got := range map[string]*string{
		"Address.hwaddr":        address.Hwaddr,
		"Address.interface":     address.Interface,
		"Address.comment":       address.Comment,
		"Range.name":            rng.Name,
		"Range.comment":         rng.Comment,
		"Range.dhcp_host":       rng.DhcpHost,
		"FixedAddress.name":     fixed.Name,
		"FixedAddress.hostname": fixed.Hostname,
		"FixedAddress.comment":  fixed.Comment,
	} {
		switch {
		case got == nil:
			t.Errorf("%s is missing from the patch, want an empty string", field)
		case *got != "":
			t.Errorf("%s = %q in the patch, want an empty string", field, *got)
		}
	}
}
