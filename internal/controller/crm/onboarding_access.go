// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// The customer reaches their submission, and nothing else, through a
// PolicyBinding to CustomerRole in AccessNamespace, named after the
// invitation's UID. CRM creates it when the invitation is redeemed and
// deletes it when the invitation ends or the onboarding completes.

// grantAccess gives the redeemer access to their submission. It gives none
// if the redeemer no longer has the verified recipient email. After creating
// the binding, it takes it away again if staff revoked the invitation
// meanwhile.
func (r *OnboardingReconciler) grantAccess(ctx context.Context, current *invitationState) error {
	exists, err := r.bindingExists(ctx, current.OnboardingInvitation)
	if err != nil || exists {
		return err
	}

	user, err := r.readRedeemer(ctx, current)
	if err != nil {
		return err
	}
	if !hasVerifiedEmail(user, current.Spec.RecipientEmail) {
		log.FromContext(ctx).Info("the redeemer no longer has the verified recipient email; not granting access",
			"invitation", current.Name, "user", user.Name)
		return nil
	}

	submission := &crmv1alpha1.OnboardingSubmission{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); err != nil {
		return fmt.Errorf("reading submission %s: %w", current.Name, err)
	}

	binding := r.customerBinding(current.OnboardingInvitation, user, submission)
	if err := r.Client.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating PolicyBinding %s: %w", binding.Name, err)
	}
	log.FromContext(ctx).Info("granted access to the submission", "invitation", current.Name, "user", user.Name)

	return r.undoAccessIfRevoked(ctx, current)
}

// bindingExists reports whether the invitation's binding exists, reading the
// API server so one created a moment ago is found.
func (r *OnboardingReconciler) bindingExists(ctx context.Context, invitation *crmv1alpha1.OnboardingInvitation) (bool, error) {
	key := types.NamespacedName{Namespace: r.AccessNamespace, Name: BindingName(invitation)}
	switch err := r.APIReader.Get(ctx, key, &iamv1alpha1.PolicyBinding{}); {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading PolicyBinding %s: %w", key.Name, err)
	}
	return true, nil
}

// readRedeemer reads the User who redeemed the invitation.
func (r *OnboardingReconciler) readRedeemer(ctx context.Context, current *invitationState) (*iamv1alpha1.User, error) {
	user := &iamv1alpha1.User{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Status.RedeemedUserRef.Name}, user); err != nil {
		return nil, fmt.Errorf("reading the redeemer of %s: %w", current.Name, err)
	}
	return user, nil
}

// hasVerifiedEmail reports whether the User has email as their email, and
// has verified it.
func hasVerifiedEmail(user *iamv1alpha1.User, email string) bool {
	return emailKey(user.Spec.Email) == emailKey(email) &&
		user.Status.EmailVerification == iamv1alpha1.EmailVerificationStateVerified
}

// customerBinding binds the User to CustomerRole on the submission only.
func (r *OnboardingReconciler) customerBinding(invitation *crmv1alpha1.OnboardingInvitation, user *iamv1alpha1.User, submission *crmv1alpha1.OnboardingSubmission) *iamv1alpha1.PolicyBinding {
	return &iamv1alpha1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: BindingName(invitation), Namespace: r.AccessNamespace},
		Spec: iamv1alpha1.PolicyBindingSpec{
			RoleRef:  iamv1alpha1.RoleReference{Name: r.CustomerRole, Namespace: r.AccessNamespace},
			Subjects: []iamv1alpha1.Subject{{Kind: "User", Name: user.Name, UID: string(user.UID)}},
			ResourceSelector: iamv1alpha1.ResourceSelector{ResourceRef: &iamv1alpha1.ResourceReference{
				APIGroup: crmv1alpha1.GroupVersion.Group,
				Kind:     "OnboardingSubmission",
				Name:     submission.Name,
				UID:      string(submission.UID),
			}},
		},
	}
}

// undoAccessIfRevoked re-reads the invitation and deletes the binding just
// created if staff revoked the invitation, or it ended, while CRM created it.
func (r *OnboardingReconciler) undoAccessIfRevoked(ctx context.Context, current *invitationState) error {
	latest := &crmv1alpha1.OnboardingInvitation{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, latest); err != nil {
		return client.IgnoreNotFound(err)
	}
	if latest.Spec.Revoked || latest.Status.Phase != crmv1alpha1.InvitationPhaseRedeemed {
		return r.deleteBinding(ctx, latest)
	}
	return nil
}

// deleteBinding takes away the customer's access to the invitation's
// submission, if they have it.
func (r *OnboardingReconciler) deleteBinding(ctx context.Context, invitation *crmv1alpha1.OnboardingInvitation) error {
	binding := &iamv1alpha1.PolicyBinding{ObjectMeta: metav1.ObjectMeta{
		Name:      BindingName(invitation),
		Namespace: r.AccessNamespace,
	}}
	if err := r.Client.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting PolicyBinding %s: %w", binding.Name, err)
	}
	return nil
}
