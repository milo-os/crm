// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

const (
	ttl             = 7 * 24 * time.Hour
	accessNamespace = "milo-system"
	emailNamespace  = "milo-system"
	staffUser       = "340583683847097153"
	customerRole    = "crm.miloapis.com-onboarding-customer"
)

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{crmv1alpha1.AddToScheme, iamv1alpha1.AddToScheme, notificationv1alpha1.AddToScheme,
		resourcemanagerv1alpha1.AddToScheme, billingv1alpha1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// reconciler runs against a fake API server holding objs.
func reconciler(t *testing.T, objs ...client.Object) (*OnboardingReconciler, client.Client) {
	t.Helper()
	return reconcilerWith(t, interceptor.Funcs{}, objs...)
}

// reconcilerWith is reconciler with funcs intercepting the fake API server's
// calls, to make something happen at an exact moment of a reconcile.
func reconcilerWith(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) (*OnboardingReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithInterceptorFuncs(funcs).
		WithObjects(objs...).
		WithStatusSubresource(
			&crmv1alpha1.OrganizationOnboarding{},
			&crmv1alpha1.OnboardingInvitation{},
			&crmv1alpha1.OnboardingSubmission{},
			&crmv1alpha1.Person{},
			&billingv1alpha1.BillingAccount{},
			&billingv1alpha1.BillingArrangement{},
			&resourcemanagerv1alpha1.OrganizationMembership{},
			&notificationv1alpha1.Email{},
		).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, onboardingRefField, func(obj client.Object) []string {
			return []string{obj.(*crmv1alpha1.OnboardingInvitation).Spec.OnboardingRef.Name}
		}).
		WithIndex(&iamv1alpha1.User{}, userEmailIndex, func(obj client.Object) []string {
			return []string{emailKey(obj.(*iamv1alpha1.User).Spec.Email)}
		}).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, invitationRecipientIndex, func(obj client.Object) []string {
			return []string{emailKey(obj.(*crmv1alpha1.OnboardingInvitation).Spec.RecipientEmail)}
		}).
		WithIndex(&iamv1alpha1.PlatformAccess{}, platformAccessUserIndex, func(obj client.Object) []string {
			return []string{obj.(*iamv1alpha1.PlatformAccess).Spec.UserRef.Name}
		}).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, redeemedUserIndex, func(obj client.Object) []string {
			if ref := obj.(*crmv1alpha1.OnboardingInvitation).Status.RedeemedUserRef; ref != nil {
				return []string{ref.Name}
			}
			return nil
		}).
		Build()
	return &OnboardingReconciler{
		Client:                  c,
		APIReader:               c,
		InvitationTTL:           ttl,
		AccessNamespace:         accessNamespace,
		CustomerRole:            customerRole,
		EmailNamespace:          emailNamespace,
		InvitationEmailTemplate: "emailtemplates.notification.miloapis.com-organizationonboardinginvitationemailtemplate",
		OnboardingURL:           "https://cloud.example/onboarding/",
		OwnerRole:               ownerRole,
		OwnerRoleNamespace:      ownerRoleNamespace,
		CompletionEmailTemplate: "emailtemplates.notification.miloapis.com-organizationonboardingcompletedemailtemplate",
		StaffPortalURL:          "https://staff.datum.net/",
		now:                     func() time.Time { return now },
	}, c
}

func onboarding(name string, phase crmv1alpha1.OnboardingPhase) *crmv1alpha1.OrganizationOnboarding {
	return &crmv1alpha1.OrganizationOnboarding{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid")},
		Spec: crmv1alpha1.OrganizationOnboardingSpec{
			CompanyRef:          crmv1alpha1.CompanyReference{Name: "acme"},
			OpportunityRef:      crmv1alpha1.OpportunityReference{Name: "acme-sale"},
			OrganizationDetails: &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme"},
			Billing: crmv1alpha1.OnboardingBilling{OnboardingBillingTerms: crmv1alpha1.OnboardingBillingTerms{
				Currency:           crmv1alpha1.BillingCurrencyUSD,
				PaymentArrangement: crmv1alpha1.PaymentArrangementCard,
			}},
		},
		Status: crmv1alpha1.OrganizationOnboardingStatus{Phase: phase},
	}
}

// invitation is an invitation to onboarding, created age before now.
func invitation(name, onboarding string, phase crmv1alpha1.InvitationPhase, age time.Duration) *crmv1alpha1.OnboardingInvitation {
	return &crmv1alpha1.OnboardingInvitation{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid"), CreationTimestamp: metav1.NewTime(now.Add(-age))},
		Spec: crmv1alpha1.OnboardingInvitationSpec{
			OnboardingRef:  crmv1alpha1.OrganizationOnboardingReference{Name: onboarding},
			PersonRef:      crmv1alpha1.PersonReference{Name: "jane"},
			RecipientEmail: "jane@acme.example",
			InviterRef:     &crmv1alpha1.UserReference{Name: staffUser},
		},
		Status: crmv1alpha1.OnboardingInvitationStatus{Phase: phase},
	}
}

// binding is the customer's PolicyBinding for an invitation.
func binding(invitation *crmv1alpha1.OnboardingInvitation) *iamv1alpha1.PolicyBinding {
	return &iamv1alpha1.PolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: BindingName(invitation), Namespace: accessNamespace}}
}

func reconcileOnboarding(t *testing.T, r *OnboardingReconciler, name string) reconcile.Result {
	t.Helper()
	result, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return result
}

func getOnboarding(t *testing.T, c client.Client, name string) *crmv1alpha1.OrganizationOnboarding {
	t.Helper()
	o := &crmv1alpha1.OrganizationOnboarding{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, o); err != nil {
		t.Fatal(err)
	}
	return o
}

func getInvitation(t *testing.T, c client.Client, name string) *crmv1alpha1.OnboardingInvitation {
	t.Helper()
	i := &crmv1alpha1.OnboardingInvitation{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, i); err != nil {
		t.Fatal(err)
	}
	return i
}

func getSubmission(t *testing.T, c client.Client, name string) *crmv1alpha1.OnboardingSubmission {
	t.Helper()
	s := &crmv1alpha1.OnboardingSubmission{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, s); err != nil {
		t.Fatal(err)
	}
	return s
}

func assertRevoked(t *testing.T, i *crmv1alpha1.OnboardingInvitation, reason string) {
	t.Helper()
	if i.Status.Phase != crmv1alpha1.InvitationPhaseRevoked {
		t.Errorf("invitation %s phase = %q, want Revoked", i.Name, i.Status.Phase)
	}
	cond := apimeta.FindStatusCondition(i.Status.Conditions, crmv1alpha1.ConditionRevoked)
	if cond == nil || cond.Reason != reason {
		t.Errorf("invitation %s Revoked condition = %+v, want reason %s", i.Name, cond, reason)
	}
}

// submissionOf is an invitation's submission, as CRM created it.
func submissionOf(i *crmv1alpha1.OnboardingInvitation) *crmv1alpha1.OnboardingSubmission {
	return &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: i.Name},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef: i.Spec.OnboardingRef,
			InvitationRef: crmv1alpha1.OnboardingInvitationReference{Name: i.Name},
		},
	}
}

func assertSubmissionGone(t *testing.T, c client.Client, i *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Name: i.Name}, &crmv1alpha1.OnboardingSubmission{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected the submission of %s to be deleted, got %v", i.Name, err)
	}
}

func assertBindingGone(t *testing.T, c client.Client, i *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Name: BindingName(i), Namespace: accessNamespace}, &iamv1alpha1.PolicyBinding{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected the binding of %s to be deleted, got %v", i.Name, err)
	}
}
