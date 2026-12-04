// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// RedemptionReconciler redeems an onboarding's current invitation with
// redeem, in redemption.go: once exactly one verified User has the recipient
// email, it records them on the invitation. It only marks the invitation
// redeemed.
//
// It runs as its own controller because it is triggered by Users signing up
// or verifying their email, which the onboarding's lifecycle doesn't depend
// on. What follows a redemption (linking the Person, granting access, moving
// the onboarding to InProgress) is the OnboardingReconciler's, so that the
// binding is created and deleted by one controller, one onboarding at a
// time: a binding granted in parallel with a supersede could outlive its
// invitation.
type RedemptionReconciler struct {
	*OnboardingReconciler
}

// +kubebuilder:rbac:groups=iam.miloapis.com,resources=users,verbs=get;list;watch

// Reconcile returns every failure as an error, so it is retried with
// backoff; see "Reconcile errors" in CLAUDE.md.
func (r *RedemptionReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	onboarding := &crmv1alpha1.OrganizationOnboarding{}
	if err := r.Client.Get(ctx, req.NamespacedName, onboarding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	ref := onboarding.Status.CurrentInvitationRef
	if !onboarding.DeletionTimestamp.IsZero() || isFinished(onboarding) || ref == nil {
		return ctrl.Result{}, nil
	}
	invitation := &crmv1alpha1.OnboardingInvitation{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: ref.Name}, invitation); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	current := &invitationState{OnboardingInvitation: invitation}

	return ctrl.Result{}, r.redeem(ctx, current, r.clock())
}

// SetupWithManager registers the email indexes and the controller. It
// reconciles an onboarding whenever it or one of its invitations changes, or
// a User with an invitation's recipient email does.
func (r *RedemptionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := indexEmails(context.Background(), mgr); err != nil {
		return fmt.Errorf("redemption: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("redemption").
		For(&crmv1alpha1.OrganizationOnboarding{}).
		Watches(&crmv1alpha1.OnboardingInvitation{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, obj client.Object) []reconcile.Request {
				invitation, ok := obj.(*crmv1alpha1.OnboardingInvitation)
				if !ok {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: invitation.Spec.OnboardingRef.Name}}}
			})).
		Watches(&iamv1alpha1.User{}, handler.EnqueueRequestsFromMapFunc(r.onboardingsOfUser)).
		Complete(r)
}
