// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

func getBinding(c client.Client, i *crmv1alpha1.OnboardingInvitation) (*iamv1alpha1.PolicyBinding, error) {
	binding := &iamv1alpha1.PolicyBinding{}
	err := c.Get(context.Background(), types.NamespacedName{Name: BindingName(i), Namespace: accessNamespace}, binding)
	return binding, err
}

func TestNoAccessWhenTheRedeemerNoLongerMatches(t *testing.T) {
	// Redeemed earlier; the User has since changed their email.
	r, c, o, i := sentTo(t, user("jane-user", "jane@elsewhere.example", true))
	redeemed := getInvitation(t, c, i.Name)
	redeemed.Status.Phase = crmv1alpha1.InvitationPhaseRedeemed
	redeemed.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	if err := c.Status().Update(context.Background(), redeemed); err != nil {
		t.Fatal(err)
	}

	reconcileOnboarding(t, r, o.Name)

	if _, err := getBinding(c, i); !apierrors.IsNotFound(err) {
		t.Errorf("expected no binding for a User without the recipient email, got %v", err)
	}
}

// TestASupersededInvitationKeepsNoBinding is the race seen end to end: a
// redemption pass running after a resend must not grant the superseded
// invitation access again.
func TestASupersededInvitationKeepsNoBinding(t *testing.T) {
	r, c, o, i := sentTo(t, user("jane-user", "jane@acme.example", true))
	reconcileOnboarding(t, r, o.Name)
	if _, err := getBinding(c, i); err != nil {
		t.Fatalf("expected the first invitation's binding: %v", err)
	}

	// Staff resend: the newer invitation supersedes the first.
	resend := invitation("acme-onboarding-jane-2", o.Name, "", time.Second)
	resend.ResourceVersion = ""
	if err := c.Create(context.Background(), resend); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r, o.Name)
	assertRevoked(t, getInvitation(t, c, i.Name), crmv1alpha1.ReasonSuperseded)
	assertBindingGone(t, c, i)

	// Later passes of both controllers never bring it back.
	reconcileOnboarding(t, r, o.Name)
	reconcileOnboarding(t, r, o.Name)
	assertBindingGone(t, c, i)
	if _, err := getBinding(c, resend); err != nil {
		t.Errorf("expected the new invitation's binding: %v", err)
	}
}
