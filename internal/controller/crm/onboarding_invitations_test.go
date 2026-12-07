// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

func TestSendingAnInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	i := invitation("acme-onboarding-jane", o.Name, "", time.Minute)
	r, c := reconciler(t, o, i)

	result := reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseInvited {
		t.Errorf("onboarding phase = %q, want Invited", got.Status.Phase)
	}
	if got.Status.CurrentInvitationRef == nil || got.Status.CurrentInvitationRef.Name != i.Name {
		t.Errorf("currentInvitationRef = %+v, want %s", got.Status.CurrentInvitationRef, i.Name)
	}
	if got.Status.InvoiceAuthorization != nil {
		t.Errorf("a card onboarding shouldn't record an invoice authorization, got %+v", got.Status.InvoiceAuthorization)
	}

	sent := getInvitation(t, c, i.Name)
	if sent.Status.Phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("invitation phase = %q, want Sent", sent.Status.Phase)
	}
	if sent.Status.SentTime == nil || !sent.Status.SentTime.Time.Equal(now) {
		t.Errorf("sentTime = %v, want %v", sent.Status.SentTime, now)
	}
	if sent.Status.ExpiresAt == nil || !sent.Status.ExpiresAt.Time.Equal(now.Add(ttl)) {
		t.Errorf("expiresAt = %v, want %v", sent.Status.ExpiresAt, now.Add(ttl))
	}
	if result.RequeueAfter != ttl+time.Second {
		t.Errorf("RequeueAfter = %v, want the time to expiry", result.RequeueAfter)
	}

	submission := getSubmission(t, c, i.Name)
	if submission.Spec.OnboardingRef.Name != o.Name || submission.Spec.InvitationRef.Name != i.Name {
		t.Errorf("submission references = %+v", submission.Spec)
	}
	if submission.Spec.OrganizationDetails == nil || submission.Spec.OrganizationDetails.DisplayName != "Acme" {
		t.Errorf("submission wasn't seeded from the onboarding: %+v", submission.Spec.OrganizationDetails)
	}
	terms := submission.Status.Terms
	if terms == nil || terms.CompanyRef.Name != "acme" || terms.Billing.Currency != crmv1alpha1.BillingCurrencyUSD ||
		terms.Billing.PaymentArrangement != crmv1alpha1.PaymentArrangementCard || terms.InvoiceAuthorization != nil {
		t.Errorf("submission status.terms = %+v, want the onboarding's", terms)
	}
	if len(submission.OwnerReferences) != 1 || submission.OwnerReferences[0].Name != i.Name {
		t.Errorf("submission owner = %+v, want the invitation", submission.OwnerReferences)
	}

	// A second pass changes nothing.
	reconcileOnboarding(t, r, o.Name)
	again := getInvitation(t, c, i.Name)
	if !again.Status.SentTime.Time.Equal(now) {
		t.Errorf("a second pass resent the invitation: %v", again.Status.SentTime)
	}
}

func TestNewerInvitationSupersedesOlder(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	older := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	newer := invitation("acme-onboarding-bob", o.Name, "", time.Minute)
	corrected := submissionOf(older)
	corrected.Spec.OrganizationDetails = &crmv1alpha1.OnboardingOrganizationDetails{DisplayName: "Acme Corrected"}
	r, c := reconciler(t, o, older, newer, corrected, binding(older))

	reconcileOnboarding(t, r, o.Name)

	assertRevoked(t, getInvitation(t, c, older.Name), crmv1alpha1.ReasonSuperseded)
	assertBindingGone(t, c, older)
	assertSubmissionGone(t, c, older)
	if getInvitation(t, c, newer.Name).Status.Phase != crmv1alpha1.InvitationPhaseSent {
		t.Errorf("the newer invitation wasn't sent")
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.CurrentInvitationRef.Name != newer.Name {
		t.Errorf("currentInvitationRef = %s, want %s", got.Status.CurrentInvitationRef.Name, newer.Name)
	}
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseInvited {
		t.Errorf("a replaced recipient should put the onboarding back to Invited, got %q", got.Status.Phase)
	}
	seeded := getSubmission(t, c, newer.Name)
	// The new submission starts again from the onboarding; the older one's
	// corrections are gone with it.
	if seeded.Spec.OrganizationDetails == nil || seeded.Spec.OrganizationDetails.DisplayName != "Acme" {
		t.Errorf("the new submission wasn't seeded from the onboarding: %+v", seeded.Spec.OrganizationDetails)
	}
	if seeded.Status.Terms == nil || seeded.Status.Terms.CompanyRef != o.Spec.CompanyRef || seeded.Status.Terms.Billing.Currency != crmv1alpha1.BillingCurrencyUSD {
		t.Errorf("the new submission's terms aren't the onboarding's: %+v", seeded.Status.Terms)
	}
}

func TestSameSecondInvitationsAreOrderedByName(t *testing.T) {
	o := onboarding("acme-onboarding", "")
	a := invitation("acme-onboarding-a", o.Name, "", time.Minute)
	b := invitation("acme-onboarding-b", o.Name, "", time.Minute)
	r, c := reconciler(t, o, a, b)

	reconcileOnboarding(t, r, o.Name)

	if getOnboarding(t, c, o.Name).Status.CurrentInvitationRef.Name != b.Name {
		t.Errorf("expected %s to be current", b.Name)
	}
	assertRevoked(t, getInvitation(t, c, a.Name), crmv1alpha1.ReasonSuperseded)
}

func TestStaffRevokingAnInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Spec.Revoked = true
	r, c := reconciler(t, o, i, submissionOf(i), binding(i))

	reconcileOnboarding(t, r, o.Name)

	assertRevoked(t, getInvitation(t, c, i.Name), crmv1alpha1.ReasonRevokedByStaff)
	assertBindingGone(t, c, i)
	assertSubmissionGone(t, c, i)
	if ref := getOnboarding(t, c, o.Name).Status.CurrentInvitationRef; ref != nil {
		t.Errorf("currentInvitationRef = %+v, want none", ref)
	}
}

func TestInvitationExpires(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, 8*24*time.Hour)
	i.Status.ExpiresAt = ptrTime(now.Add(-time.Hour))
	r, c := reconciler(t, o, i, submissionOf(i))

	reconcileOnboarding(t, r, o.Name)

	expired := getInvitation(t, c, i.Name)
	if expired.Status.Phase != crmv1alpha1.InvitationPhaseExpired {
		t.Errorf("phase = %q, want Expired", expired.Status.Phase)
	}
	if cond := apimeta.FindStatusCondition(expired.Status.Conditions, crmv1alpha1.ConditionExpired); cond == nil || cond.Reason != crmv1alpha1.ReasonNotRedeemedInTime {
		t.Errorf("Expired condition = %+v", cond)
	}
	if ref := getOnboarding(t, c, o.Name).Status.CurrentInvitationRef; ref != nil {
		t.Errorf("currentInvitationRef = %+v, want none", ref)
	}
	assertSubmissionGone(t, c, i)
}

func TestRedeemedInvitationDoesNotExpire(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, 8*24*time.Hour)
	i.Status.ExpiresAt = ptrTime(now.Add(-time.Hour))
	r, c := reconciler(t, o, i)

	result := reconcileOnboarding(t, r, o.Name)

	if getInvitation(t, c, i.Name).Status.Phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("a redeemed invitation expired")
	}
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %v, want none for a redeemed invitation", result.RequeueAfter)
	}
}

func TestStaffRevokingAnUnredeemedInvitation(t *testing.T) {
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInvited)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseSent, time.Minute)
	i.Status.ExpiresAt = ptrTime(now.Add(time.Hour))
	i.Spec.Revoked = true
	r, c := reconciler(t, o, i, submissionOf(i))

	result := reconcileOnboarding(t, r, o.Name)

	assertRevoked(t, getInvitation(t, c, i.Name), crmv1alpha1.ReasonRevokedByStaff)
	assertSubmissionGone(t, c, i)
	if ref := getOnboarding(t, c, o.Name).Status.CurrentInvitationRef; ref != nil {
		t.Errorf("currentInvitationRef = %+v, want none", ref)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %v, want none: a revoked invitation doesn't expire", result.RequeueAfter)
	}
}
