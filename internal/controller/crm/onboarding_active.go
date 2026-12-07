// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// reconcileActive handles an onboarding before the customer submits: Draft,
// Invited, and InProgress. In order, it:
//
//  1. ends the invitations that should end, and picks the current one;
//  2. sends the current invitation, if it isn't sent yet;
//  3. redeems it, once one verified User has the recipient email;
//  4. gets the redeemer ready to fill in their submission; and
//  5. takes the submission as final once they submit, moving to Completing.
//
// saved is the onboarding's status as last written, for the one save this
// phase makes before the end of the pass.
func (r *OnboardingReconciler) reconcileActive(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, saved *crmv1alpha1.OrganizationOnboardingStatus) (ctrl.Result, error) {
	now := r.clock()

	invitations, err := r.invitationsOf(ctx, onboarding.Name)
	if err != nil {
		return ctrl.Result{}, err
	}

	if onboarding.Spec.Cancelled {
		cancelled, err := r.cancelOnboarding(ctx, onboarding, invitations, now)
		if err != nil || cancelled {
			return ctrl.Result{}, err
		}
	}

	current, err := r.reconcileInvitations(ctx, invitations, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	recordCurrentInvitation(onboarding, current)
	if current == nil {
		return ctrl.Result{}, nil
	}

	if needsSending(current) {
		if err := r.sendCurrentInvitation(ctx, onboarding, saved, current, now); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.syncInvitationDelivery(ctx, current); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.redeemInvitation(ctx, current, now); err != nil {
		return ctrl.Result{}, err
	}
	if !isRedeemed(current) {
		// Nobody has redeemed it yet; a User signing up brings CRM back, and
		// so does the invitation's expiry.
		return requeueAtExpiry(current, now), nil
	}

	if err := r.finishRedemption(ctx, onboarding, current); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reconcilePlatformAccess(ctx, onboarding, current.Status.RedeemedUserRef.Name); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, r.acceptSubmission(ctx, onboarding, current, now)
}

// cancelOnboarding revokes every live invitation and moves the onboarding to
// Cancelled, which is final. It reports whether it cancelled.
//
// An onboarding the customer already submitted can't be cancelled: it goes on
// to complete. The webhook refuses such a cancel, but a cancel and a submit
// can both pass admission at the same moment, so CRM checks again here. Each
// submission is deleted only at the version CRM read, so a submit that lands
// meanwhile stops the delete, and the next pass finds it submitted.
func (r *OnboardingReconciler) cancelOnboarding(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, invitations []*invitationState, now time.Time) (bool, error) {
	submitted, err := r.submittedInvitation(ctx, liveInvitations(invitations))
	if err != nil {
		return false, err
	}
	if submitted != nil {
		log.FromContext(ctx).Info("the customer submitted before the onboarding was cancelled; completing it", "invitation", submitted.Name)
		return false, nil
	}

	for _, invitation := range invitations {
		if !isEnded(invitation) {
			revokeInvitation(invitation, crmv1alpha1.ReasonOnboardingCancelled, "The onboarding was cancelled.", now)
		}
	}
	if err := r.saveEndedInvitations(ctx, invitations); err != nil {
		return false, err
	}

	onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseCancelled
	onboarding.Status.CurrentInvitationRef = nil
	onboarding.Status.ObservedGeneration = onboarding.Generation
	log.FromContext(ctx).Info("cancelled onboarding")
	return true, nil
}

// recordCurrentInvitation names the current invitation on the onboarding.
func recordCurrentInvitation(onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) {
	onboarding.Status.ObservedGeneration = onboarding.Generation

	if current == nil {
		onboarding.Status.CurrentInvitationRef = nil
		// The customer's invitation was revoked and nobody replaced it, so
		// nobody is working on the onboarding any more.
		if onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseInProgress {
			onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseInvited
		}
	} else {
		onboarding.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: current.Name}
	}

	// PlatformAccessReady is about the current invitation's redeemer; without
	// one, it says nothing.
	if current == nil || !isRedeemed(current) {
		apimeta.RemoveStatusCondition(&onboarding.Status.Conditions, crmv1alpha1.ConditionPlatformAccessReady)
	}
}

// sendCurrentInvitation locks the onboarding and sends its current
// invitation. The submission is seeded from the onboarding, so the lock is
// saved first: no staff edit can slip in between.
func (r *OnboardingReconciler) sendCurrentInvitation(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, saved *crmv1alpha1.OrganizationOnboardingStatus, current *invitationState, now time.Time) error {
	lockForSending(onboarding, current, now)
	if err := r.saveStatus(ctx, onboarding, saved); err != nil {
		return err
	}
	return r.sendInvitation(ctx, onboarding, current, now)
}

// lockForSending moves the onboarding to Invited, which locks its spec,
// including from InProgress when a new invitation replaces a recipient who
// had started. On the first Invoice send, it records the sender as who
// authorized invoicing.
func lockForSending(onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState, now time.Time) {
	switch onboarding.Status.Phase {
	case "", crmv1alpha1.OnboardingPhaseDraft, crmv1alpha1.OnboardingPhaseInProgress:
		onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseInvited
	}

	if onboarding.Spec.Billing.PaymentArrangement == crmv1alpha1.PaymentArrangementInvoice &&
		onboarding.Status.InvoiceAuthorization == nil && current.Spec.InviterRef != nil {
		onboarding.Status.InvoiceAuthorization = &crmv1alpha1.InvoiceAuthorization{
			UserRef: *current.Spec.InviterRef,
			Time:    metav1.NewTime(now),
		}
	}
}
