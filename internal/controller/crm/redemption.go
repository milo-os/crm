// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// CustomerRole is the role a redeemer is bound to on their submission;
// config/components/iam installs it in the access namespace.
const CustomerRole = "crm.miloapis.com-onboarding-customer"

// Indexes in the manager's cache, matching Users and invitations by email.
// Milo doesn't normalise User.spec.email, so both sides are lower-cased.
const (
	userEmailIndex           = "crm.miloapis.com/user-email"
	invitationRecipientIndex = "crm.miloapis.com/recipient-email"
)

// ConditionRedeemed is False on a sent invitation CRM can't redeem; the
// reason says why. It is removed once the invitation is redeemed.
const ConditionRedeemed = "Redeemed"

// ReasonMultipleUsersMatch is why CRM won't redeem an invitation whose
// recipient email more than one verified User has: it doesn't guess.
const ReasonMultipleUsersMatch = "MultipleUsersMatch"

// emailKey is an email address as the indexes store it.
func emailKey(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// redeem redeems the current invitation once it is sent and exactly one
// verified User has its recipient email: CRM records the User on the
// invitation. With more than one, it redeems no one and says so on the
// invitation, for staff to resolve.
func (r *OnboardingReconciler) redeem(ctx context.Context, current *invitationState, now time.Time) error {
	if current.Status.Phase != crmv1alpha1.InvitationPhaseSent {
		return nil
	}
	users := &iamv1alpha1.UserList{}
	if err := r.Client.List(ctx, users, client.MatchingFields{userEmailIndex: emailKey(current.Spec.RecipientEmail)}); err != nil {
		return fmt.Errorf("listing Users for invitation %s: %w", current.Name, err)
	}
	var verified []iamv1alpha1.User
	for _, user := range users.Items {
		if user.Status.EmailVerification == iamv1alpha1.EmailVerificationStateVerified {
			verified = append(verified, user)
		}
	}

	switch len(verified) {
	case 0:
		return nil
	case 1:
		current.Status.Phase = crmv1alpha1.InvitationPhaseRedeemed
		current.Status.RedeemedUserRef = &crmv1alpha1.UserReference{Name: verified[0].Name}
		current.Status.RedeemedTime = ptrTime(now)
		apimeta.RemoveStatusCondition(&current.Status.Conditions, ConditionRedeemed)
	default:
		changed := apimeta.SetStatusCondition(&current.Status.Conditions, metav1.Condition{
			Type:               ConditionRedeemed,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: current.Generation,
			LastTransitionTime: metav1.NewTime(now),
			Reason:             ReasonMultipleUsersMatch,
			Message:            fmt.Sprintf("%d verified Users have the recipient email; CRM redeems no one until only one does.", len(verified)),
		})
		if !changed {
			return nil
		}
	}
	current.Status.ObservedGeneration = current.Generation
	if err := r.Client.Status().Update(ctx, current.OnboardingInvitation); err != nil {
		return fmt.Errorf("redeeming invitation %s: %w", current.Name, err)
	}
	if current.Status.RedeemedUserRef != nil {
		log.FromContext(ctx).Info("redeemed invitation", "invitation", current.Name, "user", current.Status.RedeemedUserRef.Name)
	}
	return nil
}

// finishRedemption does what follows a redemption, each step only once: it
// links the Person to the redeemer, grants the redeemer access to their
// submission, and moves the onboarding to InProgress. It runs on every pass
// while the invitation is redeemed, so a step that failed is retried.
func (r *OnboardingReconciler) finishRedemption(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) error {
	if err := r.linkPerson(ctx, current); err != nil {
		return err
	}
	if err := r.grantAccess(ctx, current); err != nil {
		return err
	}
	if onboarding.Status.Phase != crmv1alpha1.OnboardingPhaseInvited {
		return nil
	}
	onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseInProgress
	if err := r.Client.Status().Update(ctx, onboarding); err != nil {
		return fmt.Errorf("moving onboarding to InProgress: %w", err)
	}
	return nil
}

// linkPerson records the redeemer on the invitation's Person. A Person
// already linked to another User keeps that link, which can't change.
func (r *OnboardingReconciler) linkPerson(ctx context.Context, current *invitationState) error {
	person := &crmv1alpha1.Person{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Spec.PersonRef.Name}, person); err != nil {
		return client.IgnoreNotFound(err)
	}
	switch {
	case person.Status.UserRef == nil:
	case *person.Status.UserRef == *current.Status.RedeemedUserRef:
		return nil
	default:
		log.FromContext(ctx).Info("the Person is already linked to another User; leaving it",
			"person", person.Name, "user", person.Status.UserRef.Name)
		return nil
	}
	person.Status.UserRef = current.Status.RedeemedUserRef.DeepCopy()
	if err := r.Client.Status().Update(ctx, person); err != nil {
		return fmt.Errorf("linking Person %s to their User: %w", person.Name, err)
	}
	return nil
}

// grantAccess creates the PolicyBinding that lets the redeemer read and update
// their submission, and nothing else. Before creating it, CRM checks the User
// still has the verified recipient email; after, it re-reads the invitation
// and deletes the binding if staff revoked it in the meantime.
func (r *OnboardingReconciler) grantAccess(ctx context.Context, current *invitationState) error {
	key := types.NamespacedName{Namespace: r.AccessNamespace, Name: BindingName(current.OnboardingInvitation)}
	err := r.APIReader.Get(ctx, key, &iamv1alpha1.PolicyBinding{})
	switch {
	case err == nil:
		return nil
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("reading PolicyBinding %s: %w", key.Name, err)
	}

	user := &iamv1alpha1.User{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Status.RedeemedUserRef.Name}, user); err != nil {
		return fmt.Errorf("reading the redeemer of %s: %w", current.Name, err)
	}
	if emailKey(user.Spec.Email) != emailKey(current.Spec.RecipientEmail) ||
		user.Status.EmailVerification != iamv1alpha1.EmailVerificationStateVerified {
		log.FromContext(ctx).Info("the redeemer no longer has the verified recipient email; not granting access",
			"invitation", current.Name, "user", user.Name)
		return nil
	}
	submission := &crmv1alpha1.OnboardingSubmission{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); err != nil {
		return fmt.Errorf("reading submission %s: %w", current.Name, err)
	}

	binding := &iamv1alpha1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		Spec: iamv1alpha1.PolicyBindingSpec{
			RoleRef:  iamv1alpha1.RoleReference{Name: CustomerRole, Namespace: r.AccessNamespace},
			Subjects: []iamv1alpha1.Subject{{Kind: "User", Name: user.Name, UID: string(user.UID)}},
			ResourceSelector: iamv1alpha1.ResourceSelector{ResourceRef: &iamv1alpha1.ResourceReference{
				APIGroup: crmv1alpha1.GroupVersion.Group,
				Kind:     "OnboardingSubmission",
				Name:     submission.Name,
				UID:      string(submission.UID),
			}},
		},
	}
	if err := r.Client.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating PolicyBinding %s: %w", key.Name, err)
	}
	log.FromContext(ctx).Info("granted access to the submission", "invitation", current.Name, "user", user.Name)

	// Staff may have revoked the invitation while the binding was created.
	latest := &crmv1alpha1.OnboardingInvitation{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, latest); err != nil {
		return client.IgnoreNotFound(err)
	}
	if latest.Spec.Revoked || latest.Status.Phase != crmv1alpha1.InvitationPhaseRedeemed {
		return r.deleteBinding(ctx, latest)
	}
	return nil
}

// acceptSubmission takes the current invitation's submission as final once
// the customer submitted it: it records the submission, the submitter, and
// the time, and moves the onboarding to Completing, in one write.
func (r *OnboardingReconciler) acceptSubmission(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState, now time.Time) error {
	submission := &crmv1alpha1.OnboardingSubmission{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !submission.Spec.Submitted || onboarding.Status.Submission != nil {
		return nil
	}
	onboarding.Status.Submission = &crmv1alpha1.OnboardingSubmissionRecord{
		SubmissionRef: crmv1alpha1.OnboardingSubmissionReference{Name: submission.Name},
		SubmittedBy:   *current.Status.RedeemedUserRef,
		Time:          metav1.NewTime(now),
	}
	onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseCompleting
	if err := r.Client.Status().Update(ctx, onboarding); err != nil {
		return fmt.Errorf("recording the submission: %w", err)
	}
	log.FromContext(ctx).Info("the customer submitted the onboarding", "submission", submission.Name)
	return nil
}

// indexEmails indexes Users by email and invitations by recipient email, so
// redemption can match them.
func indexEmails(ctx context.Context, mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, &iamv1alpha1.User{}, userEmailIndex, func(obj client.Object) []string {
		return []string{emailKey(obj.(*iamv1alpha1.User).Spec.Email)}
	}); err != nil {
		return fmt.Errorf("indexing Users by email: %w", err)
	}
	if err := mgr.GetFieldIndexer().IndexField(ctx, &crmv1alpha1.OnboardingInvitation{}, invitationRecipientIndex, func(obj client.Object) []string {
		return []string{emailKey(obj.(*crmv1alpha1.OnboardingInvitation).Spec.RecipientEmail)}
	}); err != nil {
		return fmt.Errorf("indexing invitations by recipient email: %w", err)
	}
	return nil
}

// onboardingsOfUser maps a User to the onboardings with an invitation for
// their email, so a User signing up or verifying their email redeems it.
func (r *OnboardingReconciler) onboardingsOfUser(ctx context.Context, obj client.Object) []reconcile.Request {
	invitations := &crmv1alpha1.OnboardingInvitationList{}
	if err := r.Client.List(ctx, invitations, client.MatchingFields{invitationRecipientIndex: emailKey(obj.(*iamv1alpha1.User).Spec.Email)}); err != nil {
		log.FromContext(ctx).Error(err, "listing invitations for a User", "user", obj.GetName())
		return nil
	}
	seen := map[string]bool{}
	var requests []reconcile.Request
	for _, invitation := range invitations.Items {
		if name := invitation.Spec.OnboardingRef.Name; !seen[name] {
			seen[name] = true
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
		}
	}
	return requests
}
