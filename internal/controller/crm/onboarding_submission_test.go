// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// redeemedTo is an onboarding in progress whose current invitation was
// redeemed by jane-user, with its submission.
func redeemedTo(t *testing.T, submitted bool) (*OnboardingReconciler, client.Client, *crmv1alpha1.OrganizationOnboarding, *crmv1alpha1.OnboardingInvitation) {
	t.Helper()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	s := submissionOf(i)
	s.Spec.Submitted = submitted
	r, c := reconciler(t, o, i, s, binding(i))
	return r, c, o, i
}

func TestSubmittingRecordsTheSubmission(t *testing.T) {
	r, c, o, i := redeemedTo(t, true)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting {
		t.Errorf("phase = %q, want Completing", got.Status.Phase)
	}
	record := got.Status.Submission
	if record == nil || record.SubmissionRef.Name != i.Name || record.SubmittedBy.Name != "jane-user" || !record.Time.Time.Equal(now) {
		t.Errorf("status.submission = %+v, want %s by jane-user at %v", record, i.Name, now)
	}
}

func TestAnUnsubmittedSubmissionIsNotRecorded(t *testing.T) {
	r, c, o, _ := redeemedTo(t, false)

	reconcileOnboarding(t, r, o.Name)

	got := getOnboarding(t, c, o.Name)
	if got.Status.Submission != nil || got.Status.Phase != crmv1alpha1.OnboardingPhaseInProgress {
		t.Errorf("onboarding status = %+v, want InProgress with no submission recorded", got.Status)
	}
}

// TestAReplacementDoesNotDiscardASubmission is staff replacing the recipient
// after the customer submitted, before CRM took the submission as final:
// the submission is kept and recorded, and the replacement is revoked.
func TestAReplacementDoesNotDiscardASubmission(t *testing.T) {
	r, c, o, i := redeemedTo(t, true)
	replacement := invitation("acme-onboarding-bob", o.Name, "", time.Second)
	replacement.Spec.PersonRef = crmv1alpha1.PersonReference{Name: "bob"}
	replacement.ResourceVersion = ""
	if err := c.Create(context.Background(), replacement); err != nil {
		t.Fatal(err)
	}

	reconcileOnboarding(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("the submitted invitation's phase = %q, want Redeemed", phase)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: i.Name}, &crmv1alpha1.OnboardingSubmission{}); err != nil {
		t.Errorf("the submitted submission was discarded: %v", err)
	}
	if _, err := getBinding(c, i); err != nil {
		t.Errorf("the submitter lost access: %v", err)
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting {
		t.Errorf("onboarding phase = %q, want Completing", got.Status.Phase)
	}
	if got.Status.Submission == nil || got.Status.Submission.SubmissionRef.Name != i.Name {
		t.Errorf("status.submission = %+v, want %s", got.Status.Submission, i.Name)
	}
	if got.Status.CurrentInvitationRef == nil || got.Status.CurrentInvitationRef.Name != i.Name {
		t.Errorf("currentInvitationRef = %+v, want the submitted invitation", got.Status.CurrentInvitationRef)
	}
	assertRevoked(t, getInvitation(t, c, replacement.Name), crmv1alpha1.ReasonOnboardingSubmitted)
	if err := c.Get(context.Background(), types.NamespacedName{Name: replacement.Name}, &crmv1alpha1.OnboardingSubmission{}); !apierrors.IsNotFound(err) {
		t.Errorf("the replacement was sent: its submission exists (%v)", err)
	}
}

// TestARevokeDoesNotDiscardASubmission covers the concurrent race where staff
// set spec.revoked on an invitation at the same time the customer submits. The
// submission wins: the invitation stays Redeemed, the submission and binding
// are kept, and the onboarding moves to Completing.
func TestARevokeDoesNotDiscardASubmission(t *testing.T) {
	r, c, o, i := redeemedTo(t, true)
	revoked := getInvitation(t, c, i.Name)
	revoked.Spec.Revoked = true
	if err := c.Update(context.Background(), revoked); err != nil {
		t.Fatal(err)
	}

	reconcileOnboarding(t, r, o.Name)

	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("the submitted invitation's phase = %q, want Redeemed", phase)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: i.Name}, &crmv1alpha1.OnboardingSubmission{}); err != nil {
		t.Errorf("the submitted submission was discarded: %v", err)
	}
	if _, err := getBinding(c, i); err != nil {
		t.Errorf("the submitter lost access: %v", err)
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting {
		t.Errorf("onboarding phase = %q, want Completing", got.Status.Phase)
	}
	if got.Status.Submission == nil || got.Status.Submission.SubmissionRef.Name != i.Name {
		t.Errorf("status.submission = %+v, want %s", got.Status.Submission, i.Name)
	}
	if got.Status.CurrentInvitationRef == nil || got.Status.CurrentInvitationRef.Name != i.Name {
		t.Errorf("currentInvitationRef = %+v, want the submitted invitation", got.Status.CurrentInvitationRef)
	}
}

// TestASubmitDuringAReplacementIsKept is the customer's submit landing while
// CRM supersedes their invitation: after CRM checked the submission, still a
// draft, but before it deleted it. The delete is conditional on the version
// CRM checked, so it is refused; the next pass sees the submit, keeps the
// submission, and revokes the replacement instead.
func TestASubmitDuringAReplacementIsKept(t *testing.T) {
	ctx := context.Background()
	o := onboarding("acme-onboarding", crmv1alpha1.OnboardingPhaseInProgress)
	i := invitation("acme-onboarding-jane", o.Name, crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	i.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: "jane-user"}
	replacement := invitation("acme-onboarding-bob", o.Name, "", time.Second)
	replacement.Spec.PersonRef = crmv1alpha1.PersonReference{Name: "bob"}

	submitted := false
	r, c := reconcilerWith(t, submitJustBeforeDelete(i.Name, &submitted), o, i, replacement, submissionOf(i), binding(i))

	// The first pass supersedes the draft's invitation, but its delete is
	// refused: the submission changed since CRM checked it.
	if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: o.Name}}); !apierrors.IsConflict(err) {
		t.Fatalf("first pass: err = %v, want a conflict on the changed submission", err)
	}
	if !submitted {
		t.Fatal("the test's submit never happened")
	}
	if phase := getInvitation(t, c, i.Name).Status.Phase; phase != crmv1alpha1.InvitationPhaseRedeemed {
		t.Errorf("after the refused delete, phase = %q, want Redeemed: nothing is ended", phase)
	}
	if _, err := getBinding(c, i); err != nil {
		t.Errorf("after the refused delete, the customer lost access: %v", err)
	}

	// The next pass sees the submit and keeps it.
	reconcileOnboarding(t, r, o.Name)

	kept := getSubmission(t, c, i.Name)
	if !kept.Spec.Submitted {
		t.Errorf("the submission = %+v, want the customer's submit", kept.Spec)
	}
	got := getOnboarding(t, c, o.Name)
	if got.Status.Phase != crmv1alpha1.OnboardingPhaseCompleting ||
		got.Status.Submission == nil || got.Status.Submission.SubmissionRef.Name != i.Name {
		t.Errorf("onboarding status = %+v, want Completing with %s recorded", got.Status, i.Name)
	}
	assertRevoked(t, getInvitation(t, c, replacement.Name), crmv1alpha1.ReasonOnboardingSubmitted)
}

// submitJustBeforeDelete has the customer submit the named submission the
// moment CRM first tries to delete it: after CRM checked it, still a draft,
// but before the delete. It sets *submitted once the submit happened.
func submitJustBeforeDelete(name string, submitted *bool) interceptor.Funcs {
	return interceptor.Funcs{
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*crmv1alpha1.OnboardingSubmission); ok && obj.GetName() == name && !*submitted {
				*submitted = true
				draft := &crmv1alpha1.OnboardingSubmission{}
				if err := cl.Get(ctx, types.NamespacedName{Name: name}, draft); err != nil {
					return err
				}
				draft.Spec.Submitted = true
				if err := cl.Update(ctx, draft); err != nil {
					return err
				}
			}
			return cl.Delete(ctx, obj, opts...)
		},
	}
}
