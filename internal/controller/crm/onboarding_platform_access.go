// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// reconcilePlatformAccess approves the redeemer/submitter's Pending
// PlatformAccess (never overriding Rejected or Suspended) and reports the
// result on ConditionPlatformAccessReady. It runs while the onboarding is
// InProgress or Completing, and stops once the onboarding completes or is
// cancelled.
func (r *OnboardingReconciler) reconcilePlatformAccess(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, user string) error {
	accesses, err := platformAccessesOf(ctx, r.Client, user)
	if err != nil {
		return err
	}
	if len(accesses) == 0 {
		log.FromContext(ctx).Info("waiting for the redeemer's PlatformAccess", "user", user)
	}
	if err := r.approvePendingPlatformAccess(ctx, onboarding, user, accesses); err != nil {
		return err
	}
	setPlatformAccessReady(onboarding, user, accesses)
	return nil
}

// approvePendingPlatformAccess approves any Pending PlatformAccess for user.
// Approved accesses are left unchanged, and Rejected/Suspended accesses are
// left as the platform or fraud system set them.
func (r *OnboardingReconciler) approvePendingPlatformAccess(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, user string, accesses []iamv1alpha1.PlatformAccess) error {
	for i := range accesses {
		access := &accesses[i]
		switch access.Spec.State {
		case iamv1alpha1.PlatformAccessStatePending:
		case iamv1alpha1.PlatformAccessStateApproved:
			continue
		default:
			log.FromContext(ctx).Info("leaving the redeemer's platform access as the platform set it",
				"user", user, "platformAccess", access.Name, "state", access.Spec.State)
			continue
		}
		access.Spec.State = iamv1alpha1.PlatformAccessStateApproved
		access.Spec.Reason = fmt.Sprintf("Approved by CRM: invited by staff to complete onboarding %s.", onboarding.Name)
		if err := r.Client.Update(ctx, access); err != nil {
			return fmt.Errorf("approving PlatformAccess %s: %w", access.Name, err)
		}
		log.FromContext(ctx).Info("approved platform access", "user", user, "platformAccess", access.Name)
	}
	return nil
}

// platformAccessesOf lists the User's PlatformAccess. Milo keeps at most one
// per User.
func platformAccessesOf(ctx context.Context, c client.Reader, user string) ([]iamv1alpha1.PlatformAccess, error) {
	accesses := &iamv1alpha1.PlatformAccessList{}
	if err := c.List(ctx, accesses, client.MatchingFields{platformAccessUserIndex: user}); err != nil {
		return nil, fmt.Errorf("listing the PlatformAccess of User %s: %w", user, err)
	}
	return accesses.Items, nil
}

// setPlatformAccessReady reports the User's PlatformAccess on the onboarding's
// PlatformAccessReady condition.
func setPlatformAccessReady(onboarding *crmv1alpha1.OrganizationOnboarding, user string, accesses []iamv1alpha1.PlatformAccess) {
	switch {
	case len(accesses) == 0:
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonWaitingForPlatformAccess,
			fmt.Sprintf("Waiting for the platform to create the PlatformAccess of User %s.", user))
	case accesses[0].Spec.State == iamv1alpha1.PlatformAccessStatePending:
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonWaitingForPlatformAccess,
			fmt.Sprintf("The PlatformAccess of User %s is Pending; CRM is approving it.", user))
	case accesses[0].Spec.State != iamv1alpha1.PlatformAccessStateApproved:
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionFalse, crmv1alpha1.ReasonPlatformAccessDenied,
			fmt.Sprintf("The PlatformAccess of User %s is %s; CRM leaves that decision to the platform, and the onboarding waits until it is Approved.", user, accesses[0].Spec.State))
	default:
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionPlatformAccessReady, metav1.ConditionTrue, crmv1alpha1.ReasonApproved,
			fmt.Sprintf("User %s can use the platform.", user))
	}
}
