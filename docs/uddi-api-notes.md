# Universal DDI API and Go SDK notes

Working notes for implementers, condensed from research on 2026-09-14 against the SDK
sources. Anything marked **verify** must be confirmed against a real tenant in the
integration tests before the behaviour is relied on.

## Module

- Use `github.com/infobloxopen/universal-ddi-go-client`, latest tag v0.4.0 (2026-07-15),
  minimum Go 1.23, Apache 2.0. Generated with OpenAPI Generator; hand-written code lives in
  `internal/` (client, rate limiter, retry) and `option/`.
- `github.com/infobloxopen/bloxone-go-client` is deprecated and must not be used. The API
  surface is identical, only the import path changed.
- Docs: the per-package `docs/*.md` files in the repo mirror the login-gated
  https://csp.infoblox.com/apidoc and are the practical reference.

## Client construction

```go
import (
    uddi "github.com/infobloxopen/universal-ddi-go-client/client"
    "github.com/infobloxopen/universal-ddi-go-client/option"
)

c := uddi.NewAPIClient(
    option.WithCSPUrl("https://csp.infoblox.com"), // default
    option.WithAPIKey(key),
    option.WithClientName("uddi-operator"),
    option.WithDefaultTags(map[string]string{...}), // merged into every taggable body
    option.WithHTTPClient(httpClient),              // carries the operator's rate-limiting RoundTripper
)
// option.WithRateLimit / WithRetry / WithRetryDisabled are NOT in v0.4.0 (master only).
c.DNSConfigurationAPI    // *dnsconfig.APIClient
c.DNSDataAPI             // *dnsdata.APIClient
c.IPAddressManagementAPI // *ipam.APIClient (IPAM and DHCP)
```

Headers on every request: `Authorization: Token <key>`, `x-infoblox-client: <clientName>`,
`x-infoblox-sdk: golang-sdk`, plus a `User-Agent` that always reports SDK version 0.1
regardless of the tag.

Environment variables honoured by the SDK (useful for integration tests):
`INFOBLOX_PORTAL_URL`, `INFOBLOX_PORTAL_KEY`, `INFOBLOX_RATE_LIMIT`,
`INFOBLOX_RATE_LIMIT_BURST`, `INFOBLOX_MAX_RETRIES`, `INFOBLOX_RETRY_MIN_WAIT`,
`INFOBLOX_RETRY_MAX_WAIT`.

## Packages

| Package | Covers |
| --- | --- |
| `dnsconfig` | View, AuthZone, ForwardZone, ACL, AuthNSG, Delegation, DNS Server, DNS Host, LBDN |
| `dnsdata` | Record (all RR types), SOA serial increment |
| `ipam` | IPSpace, AddressBlock, Subnet, Range, Address, IpamHost, **and all DHCP objects**: FixedAddress, DHCP Host, HA Group, option code / space / group / filter |
| `keys`, `inframgmt`, `infraprovision`, `dtc`, `anycast`, `dfp`, ... | not needed for the operator |

There is no `dhcp` Go package. DHCP objects are in `ipam` even though their REST paths are
under `/dhcp/...`.

All REST paths are relative to `https://csp.infoblox.com/api/ddi/v1`.

## Object reference

Every object: `Id *string` (read-only, `<domain>/<type>/<uuid>`), `Tags map[string]interface{}`,
`Comment *string`, `CreatedAt` / `UpdatedAt` read-only. Update is always **PATCH**; the
generated client serialises only fields that were explicitly set, so a partial struct is a
partial patch. Delete returns no body.

| Kind | Go type | API service | REST path | Required on create | Read-only after create |
| --- | --- | --- | --- | --- | --- |
| View | `dnsconfig.View` | `ViewAPI` | `/dns/view` | `name` | |
| AuthZone | `dnsconfig.AuthZone` | `AuthZoneAPI` | `/dns/auth_zone` | `fqdn`, `primary_type`, `view` | `fqdn`, `primary_type` |
| Record | `dnsdata.Record` | `RecordAPI` | `/dns/record` | `type`, `rdata`, and (`zone` + `name_in_zone`) or `absolute_name_spec` | `type`, `zone`, `name_in_zone` |
| IPSpace | `ipam.IPSpace` | `IpSpaceAPI` | `/ipam/ip_space` | `name` | |
| AddressBlock | `ipam.AddressBlock` | `AddressBlockAPI` | `/ipam/address_block` | `address`, `cidr`, `space` | `address`, `cidr` |
| Subnet | `ipam.Subnet` | `SubnetAPI` | `/ipam/subnet` | `address`, `cidr`, `space` | `address`, `cidr` |
| Range | `ipam.Range` | `RangeAPI` | `/ipam/range` | `start`, `end`, `space` | |
| Address | `ipam.Address` | `AddressAPI` | `/ipam/address` | `address`, `space` | `address` |
| FixedAddress | `ipam.FixedAddress` | `FixedAddressAPI` | `/dhcp/fixed_address` | `address`, `match_type`, `match_value`, `ip_space` | |
| DHCP Host | `ipam.Host` | `DhcpHostAPI` | `/dhcp/host` | read, list, update only; hosts are registered out of band | |

Constructors with required args: `dnsconfig.NewView(name)`, `dnsdata.NewRecord(rdata)`,
`ipam.NewIPSpace(name)`, `ipam.NewRange(end, start)` (note the order),
`ipam.NewAddress(address)`, `ipam.NewFixedAddress(address, matchType, matchValue)`.

### View

- `ip_spaces []string`: IP spaces bound to the view (for reverse lookups). Worth exposing.
- Delete moves the view to the Recycle Bin rather than hard-deleting. The same is
  documented for AuthZone, Record and IPSpace, and Infoblox lists Address Block, Subnet,
  Range, Fixed Address, Option Groups, Hosts and DNS Server Groups as recyclable too.
  Recycled objects are kept for 30 days (100,000 object limit). Option Codes are hard
  deleted. Whether recycled objects appear in List results, or block reuse of the same
  natural key, is undocumented; the SDK has no recycle-bin endpoint. Check both in the
  integration tests before relying on natural-key lookups after a delete.

### AuthZone

- `primary_type`: `cloud` (served by Universal DDI DNS hosts) or `external`.
- `view`: `dns/view/<uuid>`.
- Nameserver assignment is mid-migration in the API. At v0.4.0 the SDK has only the
  legacy fields: `nsgs []string`, `internal_secondaries []InternalSecondary{host}`,
  `external_primaries []ExternalPrimary{type: nsg|primary, address, fqdn, nsg,
  tsig_enabled, tsig_key}` and `external_secondaries`. The API now rejects nested NSGs,
  dual-role NSGs, more than one NSG on a zone, and an NSG combined with internal
  secondaries. The "unified nameservers" model (`nameservers []Nameserver{address, fqdn,
  host, origin: external|nios-x|nios, role: primary|secondary, stealth, tsig_enabled,
  tsig_key}` plus a read-only `version` of `v1` or `v2`, and a singular `nsg`) was merged
  to the SDK master branch on 2026-09-10 in PR #18 and is not in any tag yet. The CRD
  models the legacy fields with CEL guards and gains `nameservers` once a tag ships it.
- `warnings []Warning` (read-only) after create / update: surface in status.
- `mapped_subnet` / `mapping` are read-only and only set on reverse zones.

### Record

- Zone reference: set `zone` (`dns/auth_zone/<uuid>`) + `name_in_zone` (label relative to
  the zone, empty string for the apex), or set the synthetic `absolute_name_spec` and let
  the server derive both. `absolute_zone_name`, `dns_*` fields are read-only mirrors.
- `rdata` per type (`map[string]interface{}`):

  | type | rdata | required |
  | --- | --- | --- |
  | A / AAAA | `{"address": ip}` | address |
  | CNAME | `{"cname": fqdn}` | cname |
  | TXT | `{"text": s}` | |
  | PTR | `{"dname": fqdn}` | dname |
  | SRV | `{"priority", "weight", "port", "target"}` | priority, port, target |
  | MX | `{"preference", "exchange"}` | both |
  | NS | `{"dname": fqdn}` | dname |
  | CAA | `{"flags", "tag", "value"}` | tag, value |

- `options` (request-only): for A / AAAA `create_ptr` and `check_rmz` to auto-create the
  matching PTR; for PTR, `address` plus `view` to create by IP.
- `source []string` (read-only): `STATIC`, `SYSTEM`, `DYNAMIC`, `DELEGATED`, `DTC`. Never
  adopt or delete non-STATIC records.
- `ttl`, `disabled`, `comment`, `tags`.

### IPAM objects

- `space`: `ipam/ip_space/<uuid>` on AddressBlock, Subnet, Range, Address; `ip_space` on
  FixedAddress.
- Subnet and AddressBlock take `address` plus `cidr` (int64) separately.
- Range: `start`, `end`, `exclusion_ranges [{start, end, comment}]`, `dhcp_host`; parent
  subnet is derived by the server.
- Address: `names [{name, type}]` (both fields required; `type` is an open string, `user`
  is the only confirmed writable value), `hwaddr`, `interface`, `comment`, `tags`;
  read-only `state`, `usage`, `parent`.
- `dhcp_host` (`dhcp/host/<uuid>`) on Subnet and Range assigns the object to a DHCP-serving
  host.
- `dhcp_options []OptionItem`: `{type: "option", option_code: <id>, option_value: s}` or
  `{type: "group", group: <id>}`. Option code ids are opaque resource identifiers (the API
  path is `/dhcp/option_code`; **verify** the id prefix).
- Read-only utilisation: `utilization` / `utilization_v6` on IPSpace and AddressBlock,
  `dhcp_utilization` on Subnet, `utilization` on Range.

### Next-available allocation

Two mechanisms:

1. Dedicated endpoints on the parent service, which allocate and reserve in one call but
   take query parameters only, none of them `tags`, so the ownership tags need a follow-up
   PATCH:
   - `SubnetAPI.CreateNextAvailableIP(ctx, id).Count(1).Execute()` (`POST /ipam/subnet/{id}/nextavailableip`), same on `RangeAPI` and `AddressBlockAPI`. Takes `count` and `contiguous` only, so names, comment, `hwaddr` and `interface` need the PATCH too. `ListNextAvailableIP` previews without reserving.
   - `AddressBlockAPI.CreateNextAvailableSubnet(ctx, id).Cidr(n).Count(1)` and `CreateNextAvailableAB` for child subnets and blocks. These take `cidr`, `count`, `name` and `comment`.
2. `AddressAPI.Create` with the `address` field set to `<parent resource id>/nextavailableip`
   (`ipam/subnet/<uuid>/nextavailableip`, `ipam/range/<uuid>/nextavailableip` or
   `ipam/address_block/<uuid>/nextavailableip`) instead of a literal IP. This is exactly
   what the Infoblox Terraform provider does for `next_available_id`
   (`internal/service/ipam/model_ipamsvc_address.go`: `to.Address = id + "/nextavailableip"`),
   sending `space`, `names`, `comment`, `hwaddr`, `interface` and `tags` in the same body.
   The provider wraps each such create in a per-parent mutex.

The operator uses mechanism 2 because it is atomic with the ownership tags. The same
pattern is confirmed for child subnets and blocks: `SubnetAPI.Create` with
`address = "<address_block id>/nextavailablesubnet"` and `AddressBlockAPI.Create` with
`address = "<address_block id>/nextavailableaddressblock"`, both with `cidr` set
(`model_ipamsvc_subnet.go`, `model_ipamsvc_address_block.go`). The provider wraps all
three in a mutex keyed on the parent id with the comment "This is necessary to prevent
the same block being returned", so the API does not guarantee uniqueness under
concurrent next-available requests. The operator serialises these creates per parent id
the same way.

Mechanism 2 is not in the CSP API reference; see [Open questions](#open-questions), 1.

### FixedAddress

- `match_type`: `mac`, `client_text`, `client_hex`, `relay_text`, `relay_hex` (IPv4 only),
  `duid` (IPv6 only).
- `disable_dhcp` turns the reservation into an exclusion without deleting it.
- `hostname`, `name`, `dhcp_options`, `tags`.

## List, filter, pagination

Go builder methods map to wire query parameters: `Fields` -> `_fields`, `Filter` ->
`_filter`, `Offset` -> `_offset`, `Limit` -> `_limit`, `PageToken` -> `_page_token`,
`OrderBy` -> `_order_by`, `Tfilter` -> `_tfilter`, `TorderBy` -> `_torder_by`,
`Inherit` -> `_inherit` (`none` default, `partial`, `full`).

`_filter` grammar: JSON field names, literals (numbers, quoted strings, `null`), operators
`==`, `!=`, `>`, `>=`, `<`, `<=`, `and`, `or`, `not`, `~` (regex), `!~`, parentheses.
Examples: `fqdn=="apps.example.com."`, `name_in_zone=="www" and type=="A"`,
`address=="10.0.10.0" and cidr==24`.

`_tfilter` filters on tags. Confirmed grammar (from the Terraform provider's
`flex.ExpandFrameworkMapTagFilterString`): key and value both single-quoted, clauses
joined with ` and `, e.g. `'uddi_operator_uid'=='<uid>' and 'uddi_operator_managed'=='true'`.
Tag keys and values may contain arbitrary characters (slashes, spaces, unicode), which is
why they are always quoted. Whether tag lookups are indexed server-side is undocumented.
Infoblox docs describe two tag types, freeform (any value, optionally regex-restricted)
and restricted (fixed value set); the operator uses freeform tags.

### Pagination

The SDK's nine list responses carry no page token, only results. When `ListOptions.Limit`
is zero, the operator pages through all results with `_offset` and `_limit` in pages of
1000. The controllers' own lookups (natural key, uid tag) always set a limit of one and
make a single request; the unlimited walk serves bulk listing such as the integration
suite's cleanup.

The walk ends on an empty page, or on a page shorter than the longest page seen so far.
That stays correct if a tenant caps `_limit` below 1000, which the API documents as
possible; a short first page therefore costs one extra request that comes back empty.
More than 100 pages is an `ErrTooManyPages` error rather than an endless loop. A non-zero
limit requests one page only. Whether tenants actually cap `_limit` is unverified
(**verify**).

### Tag patch semantics

Every tag patch sends the whole tag map, which assumes a PATCH of `tags` replaces the map
rather than merging into it. Tag removal depends on that assumption. It has not been
checked against a tenant yet: `test/integration/tags_patch_test.go` logs either
`VERDICT: PATCH of tags replaces the map` or `VERDICT: PATCH of tags merges into the map`
(**verify**).

## Errors, rate limiting, retries

- Every call returns `(result, *http.Response, error)`. On status >= 300 the error is an
  unexported `GenericOpenAPIError`; the response is still non-nil, so branch on
  `resp.StatusCode`. To get the body use a structural assertion:

  ```go
  if be, ok := err.(interface{ Body() []byte }); ok { body := be.Body() }
  ```
- Duplicate creates: the OpenAPI spec documents a 409 with body
  `{"error": {"code", "message", "status"}}` only for Threat Defense (`fw`) objects; the
  `ipam`, `dnsconfig` and `dnsdata` packages document no conflict response at all, so a
  duplicate IP space, zone or record may come back as a generic 400. The reconcile loop
  does not depend on it: it looks up by natural key before every create.
- Rate limiting: the v0.4.0 tag ships no built-in rate limiter. The operator carries its own via `golang.org/x/time/rate`, injected through `option.WithHTTPClient`. Every request waits for a token from a per-Connection limiter; the wait is observed in `uddi_operator_api_ratelimit_wait_seconds{connection}` regardless of outcome.
- Retries: the v0.4.0 tag ships no built-in retry. The operator carries its own RoundTripper that retries 429, 502, 503 and 504 for GET, PATCH and DELETE. POST is never retried, because the API has no idempotency key: a create whose response was lost, or which was refused after it took effect, would be sent twice. A failed create is retried by the controller's requeue, which always precedes it with a natural-key lookup. Retries honour `Retry-After` in seconds or as an HTTP date; otherwise they back off exponentially with full jitter from 500 ms. At most 3 retries happen within 30 seconds of total waiting. A cancelled context or a deadline too near to fit another wait stops the retry loop. Request bodies are rewound with `GetBody`; a request that cannot be rewound is sent once. Each retry is counted in `uddi_operator_api_retries_total{connection,domain,method,code}` (the code is the status from the failed attempt). The transports are ordered retry, then rate limiter, then metrics, then the network, so every attempt waits for a limiter token and is counted under its own status. `Config.Timeout`, 30 seconds by default, bounds the whole call including token waits and backoff. When a later SDK tag brings a built-in retry, disable it: that retry would also repeat POSTs, and without an idempotency key a repeated create can make a second object.

## Examples

```go
// A record in an existing zone
rec := dnsdata.NewRecord(map[string]interface{}{"address": "10.0.0.5"})
rec.SetType("A")
rec.SetZone("dns/auth_zone/<uuid>")
rec.SetNameInZone("www")
rec.SetTags(map[string]interface{}{"uddi_operator_managed": "true"})
res, httpResp, err := c.DNSDataAPI.RecordAPI.Create(ctx).Body(*rec).Execute()
id := res.GetResult().GetId()

// Next-available IP, atomic with tags (the operator's path)
a := ipam.NewAddress("ipam/subnet/<uuid>/nextavailableip")
a.SetSpace("ipam/ip_space/<uuid>")
a.SetNames([]ipam.Name{{Name: "svc-web.team-a", Type: "user"}})
a.SetTags(map[string]interface{}{"uddi_operator_uid": uid})
res, httpResp, err := c.IPAddressManagementAPI.AddressAPI.Create(ctx).Body(*a).Execute()
allocated := res.GetResult().GetAddress()

// Next-available IP via the dedicated endpoint (preview / bulk only)
res2, _, err := c.IPAddressManagementAPI.SubnetAPI.CreateNextAvailableIP(ctx, subnetUUID).Count(1).Execute()
addr := res2.GetResults()[0]   // addr.GetAddress(), addr.GetId()
```

Note that the path parameter for the dedicated next-available endpoints is the bare UUID,
not the `ipam/subnet/` prefixed id (**verify**).

## Open questions

Questions only Infoblox can answer. The **verify** items above are different: the
integration suite answers those against a tenant.

1. **Next-available in the `address` field is undocumented.** The CSP API reference
   describes `address` only as `a.b.c.d` on Address and `a.b.c.d/n` on Subnet and Address
   Block. Nothing in it says a create body may carry `<parent id>/nextavailableip`,
   `/nextavailablesubnet` or `/nextavailableaddressblock` instead (mechanism 2 above), yet
   every next-available create the operator makes depends on it
   (`internal/controller/address_adapter.go`, `subnet_adapter.go`,
   `addressblock_adapter.go`). Infoblox's Terraform provider and Ansible collection use the
   same form, and `test/integration/nextavailable_test.go` shows it working today for
   addresses and subnets, but there is no contract behind it, so a server change can break
   it without notice. The suite covers neither the address block form nor concurrent
   callers.

   The documented endpoints (mechanism 1) cannot replace it, because none of them takes
   tags. Using them means a second request to PATCH the ownership tags on. A next-available
   object has no natural key, so the uid tag is the only way the operator finds it again
   (`Find` returns nothing when `spec.address` is empty). If the operator stops between the
   two requests, the object stays untagged, the next pass allocates another one, and the
   first leaks until someone deletes it by hand.

   Uniqueness under concurrent next-available requests is undocumented too. The operator's
   per-parent mutex covers one process only. It does nothing for a second operator, a
   Terraform run or a script allocating from the same parent on the same tenant.

   What the operator needs from Infoblox:
   - either document the `address`-field form as supported on Address, Subnet and Address
     Block creates, or accept a full create body (at least `tags`, and for addresses
     `names`, `hwaddr` and `interface`) on the dedicated next-available endpoints;
   - and in both cases, guarantee that concurrent next-available requests against one
     parent never return the same address, subnet or block.

   Status: to be raised with Infoblox product management (2026-11-30).
