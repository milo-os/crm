// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"testing"

	"k8s.io/client-go/rest"
)

func TestOrganizationConfig(t *testing.T) {
	cases := map[string]struct {
		host string
		want string
	}{
		"bare host":      {host: "https://milo.example", want: "https://milo.example/apis/resourcemanager.miloapis.com/v1alpha1/organizations/org-abc/control-plane"},
		"trailing slash": {host: "https://milo.example/", want: "https://milo.example/apis/resourcemanager.miloapis.com/v1alpha1/organizations/org-abc/control-plane"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			base := &rest.Config{Host: tc.host, BearerToken: "token"}

			got := OrganizationConfig(base, "org-abc")

			if got.Host != tc.want {
				t.Errorf("Host = %q, want %q", got.Host, tc.want)
			}
			if got.BearerToken != "token" {
				t.Errorf("BearerToken = %q, want the base's credentials", got.BearerToken)
			}
			if base.Host != tc.host {
				t.Errorf("base Host changed to %q", base.Host)
			}
		})
	}
}
