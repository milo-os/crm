// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// An invitation goes Pending -> Sent -> Redeemed, and can end as Expired or
// Revoked at any point before the customer submits. Only one invitation of
// an onboarding is live at a time: the current one.
//
// Unlike the onboarding's status, which is saved once at the end of a pass,
// an invitation's status is saved at each step, because the order keeps it
// safe:
//
//   - It is marked Sent only after its Email exists, so a failed send is
//     retried rather than forgotten.
//   - It is marked Redeemed before the redeemer is given access, so access
//     always belongs to a recorded redeemer.
//   - An ended invitation's submission and binding are deleted before it is
//     marked ended, so a retry still finds them to delete.

// invitationState is an invitation as this pass read it.
type invitationState struct {
	*crmv1alpha1.OnboardingInvitation
	// ended is set when this pass ended the invitation, which
	// saveEndedInvitations then saves.
	ended bool
	// submission is the invitation's submission as this pass read it, if it
	// did. Deleting the submission is conditional on that version, so a
	// submit that lands after CRM checked it is never deleted.
	submission *crmv1alpha1.OnboardingSubmission
}

// invitationsOf lists an onboarding's invitations straight from the API
// server, so one staff created a moment ago is never missed.
func (r *OnboardingReconciler) invitationsOf(ctx context.Context, onboarding string) ([]*invitationState, error) {
	list := &crmv1alpha1.OnboardingInvitationList{}
	if err := r.APIReader.List(ctx, list, client.MatchingFields{onboardingRefField: onboarding}); err != nil {
		return nil, fmt.Errorf("listing invitations of %s: %w", onboarding, err)
	}

	invitations := make([]*invitationState, 0, len(list.Items))
	for i := range list.Items {
		invitations = append(invitations, &invitationState{OnboardingInvitation: &list.Items[i]})
	}
	return invitations, nil
}

// reconcileInvitations ends the invitations that should end and returns the
// current one, or nil if none is live.
func (r *OnboardingReconciler) reconcileInvitations(ctx context.Context, invitations []*invitationState, now time.Time) (*invitationState, error) {
	submitted, err := r.submittedInvitation(ctx, liveInvitations(invitations))
	if err != nil {
		return nil, err
	}

	endRevokedAndExpired(invitations, submitted, now)
	current := chooseCurrent(liveInvitations(invitations), submitted, now)

	if err := r.saveEndedInvitations(ctx, invitations); err != nil {
		return nil, err
	}
	return current, nil
}

// submittedInvitation returns the live invitation the customer submitted
// with, or nil. It remembers each submission it reads, so ending that
// invitation only deletes the version it checked.
func (r *OnboardingReconciler) submittedInvitation(ctx context.Context, live []*invitationState) (*invitationState, error) {
	for _, invitation := range live {
		if !isRedeemed(invitation) {
			continue
		}

		submission := &crmv1alpha1.OnboardingSubmission{}
		switch err := r.APIReader.Get(ctx, types.NamespacedName{Name: invitation.Name}, submission); {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return nil, fmt.Errorf("reading submission %s: %w", invitation.Name, err)
		}

		invitation.submission = submission
		if submission.Spec.Submitted {
			return invitation, nil
		}
	}
	return nil, nil
}

// endRevokedAndExpired revokes the invitations staff revoked and expires the
// ones nobody redeemed in time. The invitation the customer submitted with
// is kept, even if staff revoked it at the same moment: the submission wins.
func endRevokedAndExpired(invitations []*invitationState, submitted *invitationState, now time.Time) {
	for _, invitation := range invitations {
		switch {
		case isEnded(invitation), invitation == submitted:
		case invitation.Spec.Revoked:
			revokeInvitation(invitation, crmv1alpha1.ReasonRevokedByStaff, "Staff revoked the invitation.", now)
		case isOverdue(invitation, now):
			expireInvitation(invitation, now)
		}
	}
}

// chooseCurrent returns the current invitation and revokes the other live
// ones. The current invitation is the one the customer submitted with, or
// else the newest.
func chooseCurrent(live []*invitationState, submitted *invitationState, now time.Time) *invitationState {
	if submitted != nil {
		for _, other := range live {
			if other != submitted {
				revokeInvitation(other, crmv1alpha1.ReasonOnboardingSubmitted, fmt.Sprintf("The customer already submitted with invitation %s.", submitted.Name), now)
			}
		}
		return submitted
	}

	if len(live) == 0 {
		return nil
	}
	newest := live[0]
	for _, older := range live[1:] {
		revokeInvitation(older, crmv1alpha1.ReasonSuperseded, fmt.Sprintf("Superseded by invitation %s.", newest.Name), now)
	}
	return newest
}

// sendInvitation creates the invitation's submission, emails the recipient,
// and marks the invitation Sent with its expiry.
func (r *OnboardingReconciler) sendInvitation(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState, now time.Time) error {
	expiresAt := now.Add(r.InvitationTTL)

	if err := r.ensureSubmission(ctx, onboarding, current); err != nil {
		return err
	}
	if err := r.ensureInvitationEmail(ctx, onboarding, current.OnboardingInvitation, expiresAt); err != nil {
		return err
	}

	current.Status.Phase = crmv1alpha1.InvitationPhaseSent
	current.Status.SentTime = ptrTime(now)
	current.Status.ExpiresAt = ptrTime(expiresAt)
	if err := r.saveInvitationStatus(ctx, current, "marking sent"); err != nil {
		return err
	}
	log.FromContext(ctx).Info("sent invitation", "invitation", current.Name)
	return nil
}

// saveEndedInvitations saves every invitation this pass ended.
func (r *OnboardingReconciler) saveEndedInvitations(ctx context.Context, invitations []*invitationState) error {
	for _, invitation := range invitations {
		if !invitation.ended {
			continue
		}
		if err := r.saveEndedInvitation(ctx, invitation); err != nil {
			return err
		}
	}
	return nil
}

// saveEndedInvitation takes away what an ended invitation gave, its
// submission and the customer's access to it, then saves it as ended. The
// submission goes first and only if it is the version CRM checked, so a
// submit that lands meanwhile stops the delete and CRM decides again.
func (r *OnboardingReconciler) saveEndedInvitation(ctx context.Context, invitation *invitationState) error {
	if err := r.deleteSubmission(ctx, invitation); err != nil {
		return err
	}
	if err := r.deleteBinding(ctx, invitation.OnboardingInvitation); err != nil {
		return err
	}
	if err := r.saveInvitationStatus(ctx, invitation, "ending"); err != nil {
		return err
	}

	invitation.ended = false
	log.FromContext(ctx).Info("ended invitation", "invitation", invitation.Name, "phase", invitation.Status.Phase)
	return nil
}

// saveInvitationStatus writes the invitation's status. doing says what for,
// in the error.
func (r *OnboardingReconciler) saveInvitationStatus(ctx context.Context, invitation *invitationState, doing string) error {
	invitation.Status.ObservedGeneration = invitation.Generation
	if err := r.Client.Status().Update(ctx, invitation.OnboardingInvitation); err != nil {
		return fmt.Errorf("%s invitation %s: %w", doing, invitation.Name, err)
	}
	return nil
}

// revokeInvitation ends the invitation as Revoked, for the reason given.
func revokeInvitation(invitation *invitationState, reason, message string, now time.Time) {
	endInvitation(invitation, crmv1alpha1.InvitationPhaseRevoked, crmv1alpha1.ConditionRevoked, reason, message, now)
}

// expireInvitation ends the invitation as Expired.
func expireInvitation(invitation *invitationState, now time.Time) {
	endInvitation(invitation, crmv1alpha1.InvitationPhaseExpired, crmv1alpha1.ConditionExpired,
		crmv1alpha1.ReasonNotRedeemedInTime, "The invitation wasn't redeemed before it expired.", now)
}

func endInvitation(invitation *invitationState, phase crmv1alpha1.InvitationPhase, condition, reason, message string, now time.Time) {
	invitation.Status.Phase = phase
	apimeta.SetStatusCondition(&invitation.Status.Conditions, metav1.Condition{
		Type:               condition,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: invitation.Generation,
		LastTransitionTime: metav1.NewTime(now),
		Reason:             reason,
		Message:            message,
	})
	invitation.Status.ObservedGeneration = invitation.Generation
	invitation.ended = true
}

// requeueAtExpiry brings CRM back just after a Sent invitation expires.
func requeueAtExpiry(invitation *invitationState, now time.Time) ctrl.Result {
	if invitation.Status.Phase != crmv1alpha1.InvitationPhaseSent || invitation.Status.ExpiresAt == nil {
		return ctrl.Result{}
	}
	return ctrl.Result{RequeueAfter: invitation.Status.ExpiresAt.Sub(now) + time.Second}
}

func needsSending(invitation *invitationState) bool {
	return invitation.Status.Phase == "" || invitation.Status.Phase == crmv1alpha1.InvitationPhasePending
}

func isRedeemed(invitation *invitationState) bool {
	return invitation.Status.Phase == crmv1alpha1.InvitationPhaseRedeemed &&
		invitation.Status.RedeemedUserRef != nil
}

func isEnded(invitation *invitationState) bool {
	return invitation.Status.Phase == crmv1alpha1.InvitationPhaseRevoked ||
		invitation.Status.Phase == crmv1alpha1.InvitationPhaseExpired
}

// isOverdue reports a Sent invitation past its expiry.
func isOverdue(invitation *invitationState, now time.Time) bool {
	return invitation.Status.Phase == crmv1alpha1.InvitationPhaseSent &&
		invitation.Status.ExpiresAt != nil && !now.Before(invitation.Status.ExpiresAt.Time)
}

// liveInvitations returns the invitations that haven't ended, newest first.
func liveInvitations(invitations []*invitationState) []*invitationState {
	var live []*invitationState
	for _, invitation := range invitations {
		if !isEnded(invitation) {
			live = append(live, invitation)
		}
	}
	sortNewestFirst(live)
	return live
}

// sortNewestFirst orders invitations by creation time, newest first, breaking
// one-second ties by name so the order is always the same.
func sortNewestFirst(invitations []*invitationState) {
	sort.SliceStable(invitations, func(i, j int) bool {
		a, b := invitations[i].CreationTimestamp, invitations[j].CreationTimestamp
		if !a.Equal(&b) {
			return b.Before(&a)
		}
		return invitations[i].Name > invitations[j].Name
	})
}
