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

package connection

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/infobloxopen/universal-ddi-go-client/dnsconfig"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	uddiv1alpha1 "github.com/IngmarVG-IB/openshiftoperator/api/v1alpha1"
	"github.com/IngmarVG-IB/openshiftoperator/internal/uddi"
)

// connectionWithSecret returns a Connection pointing at cspURL and a Resolver that finds
// its Secret.
func connectionWithSecret(cspURL string) (*uddiv1alpha1.Connection, *Resolver) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "key", Namespace: "ns"},
		Data:       map[string][]byte{uddiv1alpha1.DefaultSecretKey: []byte("not-a-real-key")},
	}
	conn := &uddiv1alpha1.Connection{
		ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "ns"},
		Spec: uddiv1alpha1.ConnectionSpec{
			CSPURL:    cspURL,
			SecretRef: uddiv1alpha1.SecretKeyRef{Name: "key"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(secret).Build()
	return conn, &Resolver{Client: c, AllowedHosts: []string{"127.0.0.1"}}
}

// TestUpdateWithoutTagsSendsNone updates a View through the real SDK client of a
// Connection with defaultTags. Universal DDI replaces the whole tag map on a PATCH, so an
// update that does not touch the tags must not carry any: sending only the defaults would
// delete the ownership tags and every tag somebody else put on the object.
func TestUpdateWithoutTagsSendsNone(t *testing.T) {
	var body map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body %q: %v", raw, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":{"id":"dns/view/1","name":"corp"}}`)
	}))
	defer srv.Close()
	original := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = original }()

	conn, r := connectionWithSecret(srv.URL)
	conn.Spec.DefaultTags = map[string]string{"env": "prod"}
	uc, err := r.ClientFor(context.Background(), conn)
	if err != nil {
		t.Fatalf("ClientFor: %v", err)
	}
	comment := "new comment"
	if _, err := uc.DNSConfig.UpdateView(context.Background(), "dns/view/1", dnsconfig.View{Name: "corp", Comment: &comment}); err != nil {
		t.Fatalf("UpdateView: %v", err)
	}
	if body["comment"] != comment {
		t.Errorf("PATCH body = %v, want the comment in it", body)
	}
	if got, sent := body["tags"]; sent {
		t.Errorf("PATCH body carries tags %v, want none", got)
	}
}

// TestClientForSharesOneClient asks for a Connection's client from several reconcilers at
// once. They must all get the same one: the rate limiter and the lock that serialises
// next-available allocation live in the client.
func TestClientForSharesOneClient(t *testing.T) {
	conn, r := connectionWithSecret("https://127.0.0.1")
	r.Factory = func(uddi.Config) (*uddi.Client, error) {
		time.Sleep(20 * time.Millisecond) // long enough for every caller to arrive
		return uddi.NewFake().Client(), nil
	}

	clients := make([]*uddi.Client, 8)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			c, err := r.ClientFor(context.Background(), conn)
			if err != nil {
				t.Errorf("ClientFor: %v", err)
			}
			clients[i] = c
		})
	}
	wg.Wait()
	for i, c := range clients {
		if c != clients[0] {
			t.Errorf("caller %d got another client than caller 0", i)
		}
	}
}
