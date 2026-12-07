// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Each invitation has one OnboardingSubmission, named after it: the form the
// customer fills in. CRM creates it when it sends the invitation, seeded from
// the onboarding, and records the terms staff agreed in its status. The
// customer edits its spec until they submit; then CRM takes it as final.

// ensureSubmission creates the invitation's submission if it doesn't exist,
// and records the agreed terms on it.
func (r *OnboardingReconciler) ensureSubmission(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) error {
	submission := &crmv1alpha1.OnboardingSubmission{}
	switch err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); {
	case apierrors.IsNotFound(err):
		if submission, err = r.createSubmission(ctx, onboarding, current); err != nil {
			return err
		}
	case err != nil:
		return fmt.Errorf("reading submission %s: %w", current.Name, err)
	}
	return r.recordSubmissionTerms(ctx, onboarding, submission)
}

// createSubmission creates the invitation's submission. If an earlier pass
// already did, it returns that one.
func (r *OnboardingReconciler) createSubmission(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) (*crmv1alpha1.OnboardingSubmission, error) {
	submission := newSubmission(onboarding, current)
	// CRM's defaulting webhook sets the same owner; setting it here keeps the
	// submission owned even where the webhook doesn't run.
	if err := controllerutil.SetOwnerReference(current.OnboardingInvitation, submission, r.Client.Scheme()); err != nil {
		return nil, err
	}

	switch err := r.Client.Create(ctx, submission); {
	case apierrors.IsAlreadyExists(err):
		if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); err != nil {
			return nil, fmt.Errorf("reading submission %s: %w", current.Name, err)
		}
	case err != nil:
		return nil, fmt.Errorf("creating submission %s: %w", submission.Name, err)
	}
	return submission, nil
}

// newSubmission is the invitation's submission, seeded with the details staff
// filled in, for the customer to complete.
func newSubmission(onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) *crmv1alpha1.OnboardingSubmission {
	return &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: current.Name},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef:       crmv1alpha1.OrganizationOnboardingReference{Name: onboarding.Name},
			InvitationRef:       crmv1alpha1.OnboardingInvitationReference{Name: current.Name},
			OrganizationDetails: onboarding.Spec.OrganizationDetails.DeepCopy(),
			Billing:             onboarding.Spec.Billing.OnboardingBillingDetails.DeepCopy(),
		},
	}
}

// recordSubmissionTerms copies the terms staff agreed into the submission's
// status. The onboarding is locked by now, so they never change afterwards.
func (r *OnboardingReconciler) recordSubmissionTerms(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, submission *crmv1alpha1.OnboardingSubmission) error {
	terms := agreedTerms(onboarding)
	if equality.Semantic.DeepEqual(submission.Status.Terms, terms) {
		return nil
	}

	submission.Status.Terms = terms
	submission.Status.ObservedGeneration = submission.Generation
	if err := r.Client.Status().Update(ctx, submission); err != nil {
		return fmt.Errorf("recording the terms of submission %s: %w", submission.Name, err)
	}
	return nil
}

// agreedTerms are what staff agreed with the customer, which the customer
// can't change: the Company, the billing terms, and who authorized invoicing.
func agreedTerms(onboarding *crmv1alpha1.OrganizationOnboarding) *crmv1alpha1.OnboardingSubmissionTerms {
	return &crmv1alpha1.OnboardingSubmissionTerms{
		CompanyRef:           onboarding.Spec.CompanyRef,
		Billing:              onboarding.Spec.Billing.OnboardingBillingTerms,
		InvoiceAuthorization: onboarding.Status.InvoiceAuthorization.DeepCopy(),
	}
}

// acceptSubmission takes the customer's submission as final once they
// submit: it records which submission, who submitted it, and when, and moves
// the onboarding to Completing.
func (r *OnboardingReconciler) acceptSubmission(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState, now time.Time) error {
	if onboarding.Status.Submission != nil {
		return nil
	}

	submission := &crmv1alpha1.OnboardingSubmission{}
	switch err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("reading submission %s: %w", current.Name, err)
	case !submission.Spec.Submitted:
		return nil
	}

	onboarding.Status.Submission = &crmv1alpha1.OnboardingSubmissionRecord{
		SubmissionRef: crmv1alpha1.OnboardingSubmissionReference{Name: submission.Name},
		SubmittedBy:   *current.Status.RedeemedUserRef,
		Time:          metav1.NewTime(now),
	}
	onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseCompleting
	log.FromContext(ctx).Info("the customer submitted the onboarding", "submission", submission.Name)
	return nil
}

// deleteSubmission deletes an ended invitation's submission, if it exists.
// If this pass read it, only that version is deleted: a submit that lands
// meanwhile makes the delete conflict, and CRM decides again.
func (r *OnboardingReconciler) deleteSubmission(ctx context.Context, invitation *invitationState) error {
	submission := &crmv1alpha1.OnboardingSubmission{ObjectMeta: metav1.ObjectMeta{Name: invitation.Name}}

	var opts []client.DeleteOption
	if checked := invitation.submission; checked != nil {
		opts = append(opts, client.Preconditions{UID: &checked.UID, ResourceVersion: &checked.ResourceVersion})
	}

	switch err := r.Client.Delete(ctx, submission, opts...); {
	case err == nil, apierrors.IsNotFound(err):
		return nil
	case apierrors.IsConflict(err):
		return fmt.Errorf("submission %s changed since CRM checked it; deciding again: %w", submission.Name, err)
	default:
		return fmt.Errorf("deleting submission %s: %w", submission.Name, err)
	}
}
