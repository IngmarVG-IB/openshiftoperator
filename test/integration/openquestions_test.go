//go:build integration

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

package integration

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	sdk "github.com/infobloxopen/universal-ddi-go-client/client"
	"github.com/infobloxopen/universal-ddi-go-client/ipam"
	"github.com/infobloxopen/universal-ddi-go-client/option"

	"github.com/IngmarVG-IB/openshiftoperator/internal/uddi"
)

// This file covers the items in docs/uddi-api-notes.md that the rest of the suite left
// unanswered: the address block form of next-available, concurrent next-available
// allocation from independent clients, whether a tenant caps _limit and whether _offset
// pages cleanly, and the path parameter form of the dedicated next-available endpoints.

// TestNextAvailableAddressBlockFromBlock covers the third next-available form
// (AddressBlockAPI.Create with address = "<address block id>/nextavailableaddressblock"
// plus cidr): two sequential allocations succeed, return distinct blocks, and carry the
// tags sent in the same body.
func TestNextAvailableAddressBlockFromBlock(t *testing.T) {
	requireAPIKey(t)
	ctx := newCtx(t)

	space, err := client.IPAM.CreateIPSpace(ctx, ipam.IPSpace{Name: objName("nextblock-space"), Tags: testTags(nil)})
	if err != nil {
		t.Fatalf("CreateIPSpace (dependency): %v", err)
	}
	spaceID := strv(space.Id)
	registerDelete(t, "ip space", spaceID, client.IPAM.DeleteIPSpace)

	parent, err := client.IPAM.CreateAddressBlock(ctx, ipam.AddressBlock{
		Address: ptr("10.73.0.0"),
		Cidr:    ptr(int64(16)),
		Space:   &spaceID,
		Tags:    testTags(nil),
	})
	if err != nil {
		t.Fatalf("CreateAddressBlock (parent): %v", err)
	}
	parentID := strv(parent.Id)
	registerDelete(t, "address block", parentID, client.IPAM.DeleteAddressBlock)

	var got []string
	for _, which := range []string{"first", "second"} {
		child, err := client.IPAM.CreateAddressBlock(ctx, ipam.AddressBlock{
			Address: ptr(parentID + uddi.NextAvailableBlockSuffix),
			Cidr:    ptr(int64(20)),
			Space:   &spaceID,
			Tags:    testTags(map[string]string{"uddi_operator_it_alloc": which}),
		})
		if err != nil {
			t.Fatalf("VERDICT: %s next-available AddressBlock create failed: %v", which, err)
		}
		registerDelete(t, "address block", strv(child.Id), client.IPAM.DeleteAddressBlock)
		if strv(child.Address) == "" {
			t.Fatalf("VERDICT: %s next-available AddressBlock create returned an empty address", which)
		}
		if !hasTag(child.Tags, "uddi_operator_it_alloc") {
			t.Fatalf("VERDICT: %s next-available AddressBlock create response did not carry the tags sent in the same body", which)
		}
		if p := strv(child.Parent); p != "" && p != parentID {
			t.Fatalf("VERDICT: next-available AddressBlock landed under %s, not the requested parent %s", p, parentID)
		}
		got = append(got, fmt.Sprintf("%s/%d", strv(child.Address), child.GetCidr()))
	}
	if got[0] == got[1] {
		t.Fatalf("VERDICT: two sequential next-available AddressBlock allocations returned the same block %s", got[0])
	}
	t.Logf("VERDICT: sequential next-available AddressBlock creates (AddressBlockAPI.Create with "+
		"address=\"<address block id>/nextavailableaddressblock\" plus cidr) succeed, return distinct "+
		"blocks (%s, then %s), and the response carries the tags sent in the same body", got[0], got[1])
}

// concurrentClients is how many independent clients TestNextAvailableConcurrentClients
// allocates with at once.
const concurrentClients = 8

// TestNextAvailableConcurrentClients answers whether the API itself keeps concurrent
// next-available allocations from one parent unique. Each goroutine gets its own
// uddi.NewSDKClient, so the operator's per-parent mutex (which lives in one client) does
// not serialise them: this is what a second operator, a Terraform run and a script on
// the same tenant look like to the server. All requests are released together.
//
// The outcome is logged, not asserted, beyond requiring at least one success: duplicates,
// errors and clean distinct results are all answers to the question.
func TestNextAvailableConcurrentClients(t *testing.T) {
	requireAPIKey(t)
	ctx := newCtx(t)

	space, err := client.IPAM.CreateIPSpace(ctx, ipam.IPSpace{Name: objName("concurrent-space"), Tags: testTags(nil)})
	if err != nil {
		t.Fatalf("CreateIPSpace (dependency): %v", err)
	}
	spaceID := strv(space.Id)
	registerDelete(t, "ip space", spaceID, client.IPAM.DeleteIPSpace)

	subnet, err := client.IPAM.CreateSubnet(ctx, ipam.Subnet{
		Address: ptr("10.72.0.0"),
		Cidr:    ptr(int64(24)),
		Space:   &spaceID,
		Tags:    testTags(nil),
	})
	if err != nil {
		t.Fatalf("CreateSubnet (dependency): %v", err)
	}
	subnetID := strv(subnet.Id)
	registerDelete(t, "subnet", subnetID, client.IPAM.DeleteSubnet)

	clients := make([]*uddi.Client, concurrentClients)
	for i := range clients {
		c, err := uddi.NewSDKClient(uddi.Config{
			CSPURL:     os.Getenv(envCSPURL),
			APIKey:     os.Getenv(envAPIKey),
			ClientName: "uddi-operator-integration-test",
		})
		if err != nil {
			t.Fatalf("building client %d: %v", i, err)
		}
		clients[i] = c
	}

	type result struct {
		addr *ipam.Address
		err  error
	}
	results := make([]result, concurrentClients)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func(i int, c *uddi.Client) {
			defer wg.Done()
			<-start
			a, err := c.IPAM.CreateAddress(ctx, ipam.Address{
				Address: subnetID + uddi.NextAvailableIPSuffix,
				Space:   &spaceID,
				Names:   []ipam.Name{{Name: fmt.Sprintf("svc-concurrent-%d", i), Type: "user"}},
				Tags:    testTags(map[string]string{"uddi_operator_it_alloc": fmt.Sprint(i)}),
			})
			results[i] = result{a, err}
		}(i, c)
	}
	close(start)
	wg.Wait()

	byAddress := map[string]int{}
	var errs []string
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, r.err.Error())
			continue
		}
		registerDelete(t, "address", strv(r.addr.Id), client.IPAM.DeleteAddress)
		byAddress[r.addr.Address]++
	}
	succeeded := concurrentClients - len(errs)
	if succeeded == 0 {
		t.Fatalf("VERDICT: all %d concurrent next-available Address creates failed; first error: %s", concurrentClients, errs[0])
	}

	var dups []string
	for a, n := range byAddress {
		if n > 1 {
			dups = append(dups, fmt.Sprintf("%s x%d", a, n))
		}
	}
	sort.Strings(dups)

	// Read back from the server too: two objects can come back with distinct responses
	// and still collide, or one response can be stale.
	listed, err := client.IPAM.ListAddresses(ctx, uddi.ListOptions{
		TFilter: uddi.TagFilter(map[string]string{tagRunKey: runID}),
		Filter:  "space=='" + spaceID + "'",
	})
	listedNote := ""
	if err != nil {
		listedNote = fmt.Sprintf("; listing them back failed: %v", err)
	} else {
		n, seen := 0, map[string]bool{}
		for _, a := range listed {
			if hasTag(a.Tags, "uddi_operator_it_alloc") {
				n++
				seen[a.Address] = true
			}
		}
		listedNote = fmt.Sprintf("; the tenant lists %d allocated addresses at %d distinct IPs", n, len(seen))
	}

	switch {
	case len(dups) > 0:
		t.Logf("VERDICT: concurrent next-available Address creates from %d independent clients handed out "+
			"the SAME address more than once (%s); %d succeeded, %d failed%s. The API does not keep "+
			"concurrent next-available allocations unique", concurrentClients, strings.Join(dups, ", "),
			succeeded, len(errs), listedNote)
	case len(errs) > 0:
		t.Logf("VERDICT: concurrent next-available Address creates from %d independent clients: %d succeeded "+
			"with distinct addresses, %d FAILED instead of getting another address%s. Errors: %s",
			concurrentClients, succeeded, len(errs), listedNote, strings.Join(uniq(errs), " | "))
	default:
		t.Logf("VERDICT: concurrent next-available Address creates from %d independent clients all succeeded "+
			"with distinct addresses%s. No collision in this run, which does not prove the API guarantees it",
			concurrentClients, listedNote)
	}
}

// TestListLimitAndOffset answers whether a tenant caps _limit below the operator's page
// size (1000) and whether _offset pages through a collection without overlap or gaps,
// which is what uddi.listAll relies on. It uses DHCP option codes because every tenant
// has a few hundred built in, so nothing has to be created.
func TestListLimitAndOffset(t *testing.T) {
	requireAPIKey(t)
	ctx := newCtx(t)

	const pageSize = 1000
	big, err := client.DHCP.ListOptionCodes(ctx, uddi.ListOptions{Limit: pageSize, OrderBy: "id"})
	if err != nil {
		t.Fatalf("VERDICT: ListOptionCodes with _limit=%d failed: %v", pageSize, err)
	}

	const small = 50
	var paged []ipam.OptionCode
	for offset := int32(0); ; offset += small {
		page, err := client.DHCP.ListOptionCodes(ctx, uddi.ListOptions{Limit: small, Offset: offset, OrderBy: "id"})
		if err != nil {
			t.Fatalf("VERDICT: ListOptionCodes with _limit=%d _offset=%d failed: %v", small, offset, err)
		}
		paged = append(paged, page...)
		if len(page) < small || offset > 10*pageSize {
			break
		}
	}

	ids := map[string]bool{}
	for _, c := range paged {
		ids[strv(c.Id)] = true
	}
	overlap := len(paged) - len(ids)

	switch {
	case overlap > 0:
		t.Logf("VERDICT: paging option codes by _offset in pages of %d returned %d duplicate ids across "+
			"pages (%d rows, %d distinct). _offset paging is NOT stable", small, overlap, len(paged), len(ids))
	case len(big) > len(ids):
		t.Logf("VERDICT: _offset paging in pages of %d MISSED rows: it found %d option codes, one page of "+
			"_limit=%d returned %d", small, len(ids), pageSize, len(big))
	case len(big) < len(ids) && len(big) < pageSize:
		t.Logf("VERDICT: the tenant CAPS _limit: _limit=%d returned %d option codes but _offset paging found %d. "+
			"uddi.listAll still pages correctly because it stops on a page shorter than the longest seen",
			pageSize, len(big), len(ids))
	case len(big) == pageSize:
		t.Logf("VERDICT: _limit=%d returned a full page of %d option codes (the tenant has %d), so no _limit "+
			"cap below %d; _offset paging in pages of %d found them with no overlap", pageSize, len(big),
			len(ids), pageSize, small)
	default:
		t.Logf("VERDICT: _limit=%d returned all %d option codes in one page, and _offset paging in pages of %d "+
			"found the same %d with no overlap. No _limit cap below %d is visible (the tenant has only %d "+
			"option codes, so a cap above that would not show)", pageSize, len(big), small, len(ids),
			len(big), len(ids))
	}
}

// TestNextAvailablePathParameter answers the note that the dedicated next-available
// endpoints take the bare uuid in the path, not the prefixed id. It uses the preview
// call (GET /ipam/subnet/{id}/nextavailableip), which reserves nothing.
func TestNextAvailablePathParameter(t *testing.T) {
	requireAPIKey(t)
	ctx := newCtx(t)

	space, err := client.IPAM.CreateIPSpace(ctx, ipam.IPSpace{Name: objName("napath-space"), Tags: testTags(nil)})
	if err != nil {
		t.Fatalf("CreateIPSpace (dependency): %v", err)
	}
	spaceID := strv(space.Id)
	registerDelete(t, "ip space", spaceID, client.IPAM.DeleteIPSpace)

	subnet, err := client.IPAM.CreateSubnet(ctx, ipam.Subnet{
		Address: ptr("10.74.0.0"),
		Cidr:    ptr(int64(24)),
		Space:   &spaceID,
		Tags:    testTags(nil),
	})
	if err != nil {
		t.Fatalf("CreateSubnet (dependency): %v", err)
	}
	subnetID := strv(subnet.Id)
	registerDelete(t, "subnet", subnetID, client.IPAM.DeleteSubnet)

	opts := []option.ClientOption{
		option.WithAPIKey(os.Getenv(envAPIKey)),
		option.WithClientName("uddi-operator-integration-test"),
	}
	if u := os.Getenv(envCSPURL); u != "" {
		opts = append(opts, option.WithCSPUrl(u))
	}
	raw := sdk.NewAPIClient(opts...)

	preview := func(id string) (int, string) {
		res, resp, err := raw.IPAddressManagementAPI.SubnetAPI.ListNextAvailableIP(ctx, id).Count(1).Execute()
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		if err != nil {
			return status, err.Error()
		}
		if len(res.Results) == 0 {
			return status, "no results"
		}
		return status, res.Results[0].Address
	}

	bareStatus, bareOut := preview(uddi.BareID(subnetID))
	fullStatus, fullOut := preview(subnetID)
	t.Logf("VERDICT: GET /ipam/subnet/{id}/nextavailableip with the bare uuid: HTTP %d (%s); "+
		"with the prefixed id %q: HTTP %d (%s)", bareStatus, bareOut, subnetID, fullStatus, fullOut)
	if bareStatus != 200 {
		t.Fatalf("VERDICT: the dedicated next-available preview rejected the bare uuid")
	}
}

// uniq returns s without repeats, in first-seen order.
func uniq(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
