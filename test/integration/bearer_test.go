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
	"net/http"
	"os"
)

const (
	// envBearer names an optional environment variable holding the JWT of an interactive
	// Cloud Services Portal login. It lets the suite run without creating an API key.
	envBearer = "UDDI_BEARER_TOKEN"
	// bearerPlaceholder stands in for UDDI_API_KEY when envBearer is used, so the SDK,
	// which only knows "Authorization: Token <key>", builds its clients as usual.
	bearerPlaceholder = "uddi-it-bearer-placeholder"
)

// useBearerToken switches the suite to a JWT when UDDI_BEARER_TOKEN is set and
// UDDI_API_KEY is not. It sets UDDI_API_KEY to bearerPlaceholder and wraps
// http.DefaultTransport, which every client in this suite ends up on, so a request that
// carries the placeholder key goes out as "Authorization: Bearer <jwt>". Requests with
// any other key, such as TestCredentialsInvalidKey's deliberately bad one, are left
// alone. Call it first in TestMain, before any client is built.
func useBearerToken() {
	token := os.Getenv(envBearer)
	if token == "" || os.Getenv(envAPIKey) != "" {
		return
	}
	_ = os.Setenv(envAPIKey, bearerPlaceholder)
	http.DefaultTransport = &bearerTransport{base: http.DefaultTransport, token: token}
}

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") != "Token "+bearerPlaceholder {
		return b.base.RoundTrip(r)
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}
