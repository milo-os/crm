// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// redeemed returns an onboarding in phase whose current invitation the
// submitter redeemed, along with its submission, User, and Company so full
// reconciliation works in both InProgress and Completing.
func redeemed(phase crmv1alpha1.OnboardingPhase) (*crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingInvitation, []client.Object) {
	o := onboarding("acme-onboarding", phase)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, 0)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: submitter}
	o.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: i.Name}

	s := submissionOf(i)
	s.UID = types.UID(i.Name + "-submission-uid")
	s.Status.Terms = &crmv1alpha1.OnboardingSubmissionTerms{
		CompanyRef: o.Spec.CompanyRef,
		Billing:    o.Spec.Billing.OnboardingBillingTerms,
	}
	u := user(submitter, i.Spec.RecipientEmail, true)
	company := &crmv1alpha1.Company{ObjectMeta: metav1.ObjectMeta{Name: o.Spec.CompanyRef.Name}, Spec: crmv1alpha1.CompanySpec{DisplayName: "Acme"}}
	extras := []client.Object{s, u, company}

	if phase == crmv1alpha1.OnboardingPhaseCompleting {
		s.Spec.Submitted = true
		o.Status.Submission = &crmv1alpha1.OnboardingSubmissionRecord{
			SubmissionRef: crmv1alpha1.OnboardingSubmissionReference{Name: s.Name},
			SubmittedBy:   crmv1alpha1.UserReference{Name: submitter},
			Time:          metav1.NewTime(now),
		}
	}
	return o, i, extras
}

func getPlatformAccess(t *testing.T, c client.Client, user string) *iamv1alpha1.PlatformAccess {
	t.Helper()
	access := &iamv1alpha1.PlatformAccess{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: user}, access); err != nil {
		t.Fatal(err)
	}
	return access
}

func TestAPendingRedeemerIsApproved(t *testing.T) {
	for _, phase := range []crmv1alpha1.OnboardingPhase{crmv1alpha1.OnboardingPhaseInProgress, crmv1alpha1.OnboardingPhaseCompleting} {
		t.Run(string(phase), func(t *testing.T) {
			o, i, extras := redeemed(phase)
			objs := append([]client.Object{o, i, platformAccess(submitter, iamv1alpha1.PlatformAccessStatePending)}, extras...)
			r, c := reconciler(t, objs...)

			reconcileOnboarding(t, r, o.Name)

			got := getPlatformAccess(t, c, submitter)
			if got.Spec.State != iamv1alpha1.PlatformAccessStateApproved || got.Spec.Reason == "" {
				t.Errorf("PlatformAccess = %s (%q), want Approved with a reason", got.Spec.State, got.Spec.Reason)
			}
			assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionTrue, crmv1alpha1.ReasonApproved)
		})
	}
}

// TestADenialIsNeverOverridden is the fraud system or an admin having
// rejected or suspended the redeemer: CRM leaves that decision in place.
func TestADenialIsNeverOverridden(t *testing.T) {
	for _, phase := range []crmv1alpha1.OnboardingPhase{crmv1alpha1.OnboardingPhaseInProgress, crmv1alpha1.OnboardingPhaseCompleting} {
		for _, state := range []iamv1alpha1.PlatformAccessState{iamv1alpha1.PlatformAccessStateRejected, iamv1alpha1.PlatformAccessStateSuspended} {
			t.Run(string(phase)+"/"+string(state), func(t *testing.T) {
				o, i, extras := redeemed(phase)
				access := platformAccess(submitter, state)
				access.Spec.Reason = "denied by the fraud system"
				objs := append([]client.Object{o, i, access}, extras...)
				r, c := reconciler(t, objs...)
				before := getPlatformAccess(t, c, submitter).ResourceVersion

				reconcileOnboarding(t, r, o.Name)

				got := getPlatformAccess(t, c, submitter)
				if got.ResourceVersion != before || got.Spec.State != state || got.Spec.Reason != "denied by the fraud system" {
					t.Errorf("PlatformAccess = %s (%q), want it left %s", got.Spec.State, got.Spec.Reason, state)
				}
			})
		}
	}
}

func TestAnApprovedRedeemerIsLeftUnchanged(t *testing.T) {
	o, i, extras := redeemed(crmv1alpha1.OnboardingPhaseInProgress)
	access := platformAccess(submitter, iamv1alpha1.PlatformAccessStateApproved)
	access.Spec.Reason = "approved by the fraud system"
	objs := append([]client.Object{o, i, access}, extras...)
	r, c := reconciler(t, objs...)
	before := getPlatformAccess(t, c, submitter).ResourceVersion

	reconcileOnboarding(t, r, o.Name)

	got := getPlatformAccess(t, c, submitter)
	if got.ResourceVersion != before || got.Spec.Reason != "approved by the fraud system" {
		t.Errorf("an Approved PlatformAccess was changed: %+v", got.Spec)
	}
}

// TestARejectionAfterRedemptionStaysRejected is CRM redeeming before the
// fraud system creates the User's PlatformAccess, which it then creates
// Rejected. However often CRM reconciles, the rejection stays.
func TestARejectionAfterRedemptionStaysRejected(t *testing.T) {
	o, i, extras := redeemed(crmv1alpha1.OnboardingPhaseInProgress)
	objs := append([]client.Object{o, i}, extras...)
	r, c := reconciler(t, objs...)

	reconcileOnboarding(t, r, o.Name)

	access := platformAccess(submitter, iamv1alpha1.PlatformAccessStateRejected)
	access.Spec.Reason = "rejected by the fraud system"
	if err := c.Create(context.Background(), access); err != nil {
		t.Fatal(err)
	}
	// Its creation maps back to the onboarding.
	requests := onboardingsOfPlatformAccess(c)(context.Background(), access)
	if len(requests) != 1 || requests[0].Name != o.Name {
		t.Fatalf("PlatformAccess maps to %v, want onboarding %s", requests, o.Name)
	}
	for range 3 {
		reconcileOnboarding(t, r, o.Name)
	}

	if got := getPlatformAccess(t, c, submitter); got.Spec.State != iamv1alpha1.PlatformAccessStateRejected || got.Spec.Reason != "rejected by the fraud system" {
		t.Errorf("PlatformAccess = %s (%q), want it left Rejected", got.Spec.State, got.Spec.Reason)
	}
}

// TestARejectionAfterApprovalStaysRejected is the fraud system rejecting
// the User after CRM approved them while they were Pending.
func TestARejectionAfterApprovalStaysRejected(t *testing.T) {
	o, i, extras := redeemed(crmv1alpha1.OnboardingPhaseCompleting)
	objs := append([]client.Object{o, i, platformAccess(submitter, iamv1alpha1.PlatformAccessStatePending)}, extras...)
	r, c := reconciler(t, objs...)
	reconcileOnboarding(t, r, o.Name)
	if got := getPlatformAccess(t, c, submitter); got.Spec.State != iamv1alpha1.PlatformAccessStateApproved {
		t.Fatalf("PlatformAccess = %s, want Approved", got.Spec.State)
	}

	got := getPlatformAccess(t, c, submitter)
	got.Spec.State = iamv1alpha1.PlatformAccessStateRejected
	got.Spec.Reason = "rejected by the fraud system"
	if err := c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		reconcileOnboarding(t, r, o.Name)
	}

	if got := getPlatformAccess(t, c, submitter); got.Spec.State != iamv1alpha1.PlatformAccessStateRejected {
		t.Errorf("PlatformAccess = %s after a rejection, want it left Rejected", got.Spec.State)
	}
}

func TestPlatformAccessIsOnlyApprovedDuringTheOnboarding(t *testing.T) {
	cases := map[string]func(*crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingInvitation){
		"invited, not redeemed": func(o *crmv1alpha1.OrganizationOnboarding, i *crmv1alpha1.OnboardingInvitation) {
			o.Status.Phase = crmv1alpha1.OnboardingPhaseInvited
			i.Status.Phase = crmv1alpha1.InvitationPhaseSent
			i.Status.RedeemedUserRef = nil
		},
		"complete": func(o *crmv1alpha1.OrganizationOnboarding, _ *crmv1alpha1.OnboardingInvitation) {
			o.Status.Phase = crmv1alpha1.OnboardingPhaseComplete
		},
		"cancelled": func(o *crmv1alpha1.OrganizationOnboarding, _ *crmv1alpha1.OnboardingInvitation) {
			o.Status.Phase = crmv1alpha1.OnboardingPhaseCancelled
		},
		"invitation revoked": func(_ *crmv1alpha1.OrganizationOnboarding, i *crmv1alpha1.OnboardingInvitation) {
			i.Status.Phase = crmv1alpha1.InvitationPhaseRevoked
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			o, i, _ := redeemed(crmv1alpha1.OnboardingPhaseInProgress)
			change(o, i)
			r, c := reconciler(t, o, i, platformAccess(submitter, iamv1alpha1.PlatformAccessStatePending))

			reconcileOnboarding(t, r, o.Name)

			if got := getPlatformAccess(t, c, submitter); got.Spec.State != iamv1alpha1.PlatformAccessStatePending {
				t.Errorf("PlatformAccess = %s, want it left Pending", got.Spec.State)
			}
		})
	}
}

// TestPlatformAccessIsReportedBeforeSubmitting is the onboarding InProgress:
// nothing else reports the customer's access yet, so a rejection shows as
// soon as it happens.
func TestPlatformAccessIsReportedBeforeSubmitting(t *testing.T) {
	cases := map[string]struct {
		access *iamv1alpha1.PlatformAccess
		status metav1.ConditionStatus
		reason string
	}{
		"not created yet": {status: metav1.ConditionFalse, reason: crmv1alpha1.ReasonWaitingForPlatformAccess},
		"pending":         {access: platformAccess(submitter, iamv1alpha1.PlatformAccessStatePending), status: metav1.ConditionTrue, reason: crmv1alpha1.ReasonApproved},
		"approved":        {access: platformAccess(submitter, iamv1alpha1.PlatformAccessStateApproved), status: metav1.ConditionTrue, reason: crmv1alpha1.ReasonApproved},
		"rejected":        {access: platformAccess(submitter, iamv1alpha1.PlatformAccessStateRejected), status: metav1.ConditionFalse, reason: crmv1alpha1.ReasonPlatformAccessDenied},
		"suspended":       {access: platformAccess(submitter, iamv1alpha1.PlatformAccessStateSuspended), status: metav1.ConditionFalse, reason: crmv1alpha1.ReasonPlatformAccessDenied},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			o, i, extras := redeemed(crmv1alpha1.OnboardingPhaseInProgress)
			objs := append([]client.Object{o, i}, extras...)
			if tc.access != nil {
				objs = append(objs, tc.access)
			}
			r, c := reconciler(t, objs...)

			reconcileOnboarding(t, r, o.Name)

			assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionPlatformAccessReady, tc.status, tc.reason)
		})
	}
}

// TestARejectionShowsAsSoonAsItHappens is the fraud system rejecting the
// customer after CRM approved them, before they submit.
func TestARejectionShowsAsSoonAsItHappens(t *testing.T) {
	o, i, extras := redeemed(crmv1alpha1.OnboardingPhaseInProgress)
	objs := append([]client.Object{o, i, platformAccess(submitter, iamv1alpha1.PlatformAccessStatePending)}, extras...)
	r, c := reconciler(t, objs...)
	reconcileOnboarding(t, r, o.Name)
	assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionTrue, crmv1alpha1.ReasonApproved)

	access := getPlatformAccess(t, c, submitter)
	access.Spec.State = iamv1alpha1.PlatformAccessStateRejected
	if err := c.Update(context.Background(), access); err != nil {
		t.Fatal(err)
	}
	reconcileOnboarding(t, r, o.Name)

	assertCondition(t, getOnboarding(t, c, o.Name), crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonPlatformAccessDenied)
}

// TestAReplacedInvitationClearsThePreviousAccess is staff replacing the
// invitation: the onboarding goes back to Invited, and the previous
// redeemer's access no longer applies.
func TestAReplacedInvitationClearsThePreviousAccess(t *testing.T) {
	o, i, _ := redeemed(crmv1alpha1.OnboardingPhaseInvited)
	i.Status.Phase = crmv1alpha1.InvitationPhaseSent
	i.Status.RedeemedUserRef = nil
	setOnboardingCondition(o, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonPlatformAccessDenied, "from the previous redeemer")
	r, c := reconciler(t, o, i)

	reconcileOnboarding(t, r, o.Name)

	if got := apimeta.FindStatusCondition(getOnboarding(t, c, o.Name).Status.Conditions, crmv1alpha1.ConditionPlatformAccessReady); got != nil {
		t.Errorf("PlatformAccessReady = %+v, want it removed", got)
	}
}
