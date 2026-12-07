// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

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

// TestCancellingAfterTheCustomerSubmitted is a cancel CRM sees only after the
// customer submitted, as when the two pass admission at the same moment. A
// submitted onboarding can't be cancelled: CRM keeps the submission and
// completes the onboarding.
func TestCancellingAfterTheCustomerSubmitted(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	o.Spec.Cancelled = true
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	s := submissionOf(i)
	s.Spec.Submitted = true
	r, c := reconciler(t, o, i, s, binding(i))

	reconcileOnboarding(t, r, o.Name)

	assertCompletingWith(t, getOnboarding(t, c, o.Name), i.Name)
	if !getSubmission(t, c, i.Name).Spec.Submitted {
		t.Errorf("the customer's submission was lost")
	}
	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("invitation phase = %q, want Redeemed", phase)
	}
}

// TestASubmitDuringACancelIsKept is the customer's submit landing while CRM
// cancels: after CRM checked the submission, still a draft, but before it
// deleted it. The delete is conditional on the version CRM checked, so it is
// refused; the next pass sees the submit and completes the onboarding.
func TestASubmitDuringACancelIsKept(t *testing.T) {
	ctx := context.Background()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	o.Spec.Cancelled = true
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}

	submitted := false
	r, c := reconcilerWith(t, submitJustBeforeDelete(i.Name, &submitted), o, i, submissionOf(i), binding(i))

	if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}}); !apierrors.IsConflict(err) {
		t.Fatalf("first pass: err = %v, want a conflict on the changed submission", err)
	}
	if !submitted {
		t.Fatal("the test's submit never happened")
	}
	if phase := getOnboarding(t, c, o.Name).Status.Phase; phase == crmv1alpha1.OnboardingPhaseCancelled {
		t.Errorf("after the refused delete, the onboarding was cancelled")
	}
	if _, err := getBinding(c, i); err != nil {
		t.Errorf("after the refused delete, the customer lost access: %v", err)
	}

	reconcileOnboarding(t, r, o.Name)

	assertCompletingWith(t, getOnboarding(t, c, o.Name), i.Name)
	if !getSubmission(t, c, i.Name).Spec.Submitted {
		t.Errorf("the customer's submission was lost")
	}
	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("invitation phase = %q, want Redeemed", phase)
	}
}

func assertCompletingWith(t *testing.T, o *crmv1alpha1.OrganizationOnboarding, submission string) {
	t.Helper()
	if o.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting ||
		o.Status.Submission == nil || o.Status.Submission.SubmissionRef.Name != submission {
		t.Errorf("onboarding status = %+v, want Completing with %s recorded", o.Status, submission)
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
