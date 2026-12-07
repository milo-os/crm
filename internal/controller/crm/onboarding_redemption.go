// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// redeemInvitation redeems the current invitation once it is Sent, not past
// its expiry, and exactly one verified User has its recipient email. When
// several do, CRM redeems nobody and says so on the Redeemed condition, so
// staff can sort it out.
func (r *OnboardingReconciler) redeemInvitation(ctx context.Context, current *invitationState, now time.Time) error {
	if current.Status.Phase != crmv1alpha1.InvitationPhaseSent || isOverdue(current, now) {
		return nil
	}

	verified, err := r.verifiedUsersByEmail(ctx, current.Spec.RecipientEmail)
	if err != nil {
		return fmt.Errorf("listing Users for invitation %s: %w", current.Name, err)
	}

	switch len(verified) {
	case 0:
		return nil

	case 1:
		markRedeemed(current, verified[0].Name, now)
		if err := r.saveInvitationStatus(ctx, current, "redeeming"); err != nil {
			return err
		}
		log.FromContext(ctx).Info("redeemed invitation", "invitation", current.Name, "user", verified[0].Name)
		return nil

	default:
		if !reportSeveralMatches(current, len(verified), now) {
			return nil
		}
		return r.saveInvitationStatus(ctx, current, "reporting the Users who match")
	}
}

// verifiedUsersByEmail lists the Users who have email as their email and
// have verified it.
func (r *OnboardingReconciler) verifiedUsersByEmail(ctx context.Context, email string) ([]iamv1alpha1.User, error) {
	users := &iamv1alpha1.UserList{}
	if err := r.Client.List(ctx, users, client.MatchingFields{userEmailIndex: emailKey(email)}); err != nil {
		return nil, err
	}

	var verified []iamv1alpha1.User
	for _, user := range users.Items {
		if user.Status.EmailVerification == iamv1alpha1.EmailVerificationStateVerified {
			verified = append(verified, user)
		}
	}
	return verified, nil
}

// markRedeemed records the User as the invitation's redeemer.
func markRedeemed(invitation *invitationState, user string, now time.Time) {
	invitation.Status.Phase = crmv1alpha1.InvitationPhaseRedeemed
	invitation.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: user}
	invitation.Status.RedeemedTime = ptrTime(now)
	apimeta.RemoveStatusCondition(&invitation.Status.Conditions, crmv1alpha1.ConditionRedeemed)
}

// reportSeveralMatches sets Redeemed to False because several verified Users
// have the recipient email. It reports whether that changed the invitation.
func reportSeveralMatches(invitation *invitationState, users int, now time.Time) bool {
	return apimeta.SetStatusCondition(&invitation.Status.Conditions, metav1.Condition{
		Type:               crmv1alpha1.ConditionRedeemed,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: invitation.Generation,
		LastTransitionTime: metav1.NewTime(now),
		Reason:             crmv1alpha1.ReasonMultipleUsersMatch,
		Message:            fmt.Sprintf("%d verified Users have the recipient email; CRM redeems no one until only one does.", users),
	})
}

// finishRedemption gets the redeemer ready to fill in their submission: it
// links their Person to their User, gives them access to the submission, and
// moves the onboarding to InProgress.
//
// The onboarding moves to InProgress even when grantAccess gives no access
// because the redeemer no longer has the verified recipient email. CRM only
// logs that case: the customer can't open their submission, and staff need
// to send a new invitation.
func (r *OnboardingReconciler) finishRedemption(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) error {
	if err := r.linkPerson(ctx, current); err != nil {
		return err
	}
	if err := r.grantAccess(ctx, current); err != nil {
		return err
	}

	if onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseInvited {
		onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseInProgress
	}
	return nil
}

// linkPerson records the redeemer as the User of the invitation's Person. A
// Person already linked to another User keeps that link, which can't change.
func (r *OnboardingReconciler) linkPerson(ctx context.Context, current *invitationState) error {
	person := &crmv1alpha1.Person{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Spec.PersonRef.Name}, person); err != nil {
		return client.IgnoreNotFound(err)
	}

	redeemer := current.Status.RedeemedUserRef
	switch {
	case person.Status.UserRef == nil:
	case *person.Status.UserRef == *redeemer:
		return nil
	default:
		log.FromContext(ctx).Info("the Person is already linked to another User; leaving it",
			"person", person.Name, "user", person.Status.UserRef.Name)
		return nil
	}

	person.Status.UserRef = redeemer.DeepCopy()
	if err := r.Client.Status().Update(ctx, person); err != nil {
		return fmt.Errorf("linking Person %s to their User: %w", person.Name, err)
	}
	return nil
}
