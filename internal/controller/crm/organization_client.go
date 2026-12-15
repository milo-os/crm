// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"fmt"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// organizationControlPlanePrefix is the path Milo reads an organization's
// parent context from: a request sent under it is made in that
// organization.
const organizationControlPlanePrefix = "/apis/resourcemanager.miloapis.com/v1alpha1/organizations/"

// OrganizationConfig returns base pointed at an organization's control plane,
// so Milo handles each request in that organization's parent context. Milo's
// quota admission takes a claim's consumer from that context: a BillingAccount
// created from the platform root has no consumer Organization, and Milo
// refuses it.
func OrganizationConfig(base *rest.Config, organization string) *rest.Config {
	c := rest.CopyConfig(base)
	c.Host = strings.TrimSuffix(base.Host, "/") + organizationControlPlanePrefix + organization + "/control-plane"
	return c
}

// OrganizationClients returns a function that builds a client for an
// organization's control plane. The clients share the manager's HTTP client
// and REST mapper, so building one per request costs no discovery.
func OrganizationClients(base *rest.Config, httpClient *http.Client, scheme *runtime.Scheme, mapper meta.RESTMapper) func(organization string) (client.Client, error) {
	return func(organization string) (client.Client, error) {
		c, err := client.New(OrganizationConfig(base, organization), client.Options{
			HTTPClient: httpClient,
			Scheme:     scheme,
			Mapper:     mapper,
		})
		if err != nil {
			return nil, fmt.Errorf("creating a client for organization %s: %w", organization, err)
		}
		return c, nil
	}
}
