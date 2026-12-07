// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

func TestInvoiceAuthorizationIsTheSender(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	o.Spec.Billing.PaymentArrangement = crmv1alpha1.PaymentArrangementInvoice
	o.Spec.Billing.AgreementReference = "MSA-7"
	o.Spec.Billing.Invoice = &crmv1alpha1.OnboardingInvoiceDetails{PurchaseOrderNumber: "PO-1"}
	i := invitation("acme-onboarding-jane", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	reconcileOnboarding(t, r, o.Name)

	auth := getOnboarding(t, c, o.Name).Status.InvoiceAuthorization
	if auth == nil || auth.UserRef.Name != staffUser || !auth.Time.Time.Equal(now) {
		t.Errorf("invoiceAuthorization = %+v, want the inviter at send time", auth)
	}
	submission := getSubmission(t, c, i.Name)
	if submission.Spec.Billing == nil || submission.Spec.Billing.Invoice == nil || submission.Spec.Billing.Invoice.PurchaseOrderNumber != "PO-1" {
		t.Errorf("submission invoice details weren't seeded: %+v", submission.Spec.Billing)
	}
	terms := submission.Status.Terms
	if terms == nil || terms.Billing.PaymentArrangement != crmv1alpha1.PaymentArrangementInvoice || terms.Billing.AgreementReference != "MSA-7" {
		t.Fatalf("submission status.terms = %+v, want the onboarding's", terms)
	}
	// The terms are recorded after the onboarding records the authorization,
	// so they carry the same one.
	if got := terms.InvoiceAuthorization; got == nil || got.UserRef.Name != staffUser || !got.Time.Time.Equal(now) {
		t.Errorf("status.terms.invoiceAuthorization = %+v, want the onboarding's", got)
	}
}

func TestCancellingAnOnboarding(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	o.Spec.Cancelled = true
	o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: "acme-onboarding-jane"}
	redeemed := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	expired := invitation("acme-onboarding-old", o.Name, crmv1alpha1.InvitationPhaseExpired, 10*24*time.Hour)
	r, c := reconciler(t, o, redeemed, expired, submissionOf(redeemed), binding(redeemed))

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCancelled || got.Status.CurrentInvitationRef != nil {
		t.Errorf("onboarding status = %+v, want Cancelled with no current invitation", got.Status)
	}
	assertRevoked(t, getInvitation(t, c, redeemed.Name), crmv1alpha1.ReasonOnboardingCancelled)
	assertBindingGone(t, c, redeemed)
	assertSubmissionGone(t, c, redeemed)
	if getInvitation(t, c, expired.Name).Status.Phase != crmv1alpha1.InvitationPhaseExpired {
		t.Errorf("an expired invitation should stay Expired")
	}
}

func TestSubmittedOnboardingIsLeftAlone(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseCompleting)
	i := invitation("acme-onboarding-bob", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	reconcileOnboarding(t, r, o.Name)

	if getInvitation(t, c, i.Name).Status.Phase != "" {
		t.Errorf("an invitation to a submitted onboarding was sent")
	}
}

func TestCancellingAnOnboardingBeforeRedemption(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	o.Spec.Cancelled = true
	sent := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	sent.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	r, c := reconciler(t, o, sent, submissionOf(sent))

	reconcileOnboarding(t, r, o.Name)

	if got := getOnboarding(t, c, o.Name); got.Status.Phase != crmv1alpha1.OnboardingPhaseCancelled {
		t.Errorf("phase = %q, want Cancelled", got.Status.Phase)
	}
	assertRevoked(t, getInvitation(t, c, sent.Name), crmv1alpha1.ReasonOnboardingCancelled)
	assertSubmissionGone(t, c, sent)
}

func TestCancellingADraftOnboarding(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	o.Spec.Cancelled = true
	r, c := reconciler(t, o)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCancelled || got.Status.CurrentInvitationRef != nil {
		t.Errorf("onboarding status = %+v, want Cancelled with no current invitation", got.Status)
	}
}

// TestRevokingRedeemedInvitationResetsPhaseAndClearsAccess verifies that
// revoking the only redeemed invitation without a replacement resets Phase
// from InProgress back to Invited and clears stale PlatformAccessReady.
func TestRevokingRedeemedInvitationResetsPhaseAndClearsAccess(t *testing.T) {
	o, i, extras := redeemed(crmv1alpha1.OnboardingPhaseInProgress)
	i.Spec.Revoked = true
	setOnboardingCondition(o, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionTrue, crmv1alpha1.ReasonApproved, "previous redeemer")
	objs := append([]client.Object{o, i}, extras...)
	r, c := reconciler(t, objs...)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseInvited {
		t.Errorf("phase = %s, want Invited", got.Status.Phase)
	}
	if got.Status.CurrentInvitationRef != nil {
		t.Errorf("currentInvitationRef = %+v, want nil", got.Status.CurrentInvitationRef)
	}
	if cond := apimeta.FindStatusCondition(got.Status.Conditions, crmv1alpha1.ConditionPlatformAccessReady); cond != nil {
		t.Errorf("PlatformAccessReady = %+v, want it removed", cond)
	}
}
