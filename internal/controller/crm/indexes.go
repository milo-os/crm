// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Selectable API-server fields and manager cache indexes.
const (
	onboardingRefField = "spec.onboardingRef.name"
	personRefField     = "spec.personRef.name"

	userEmailIndex           = "crm.miloapis.com/user-email"
	invitationRecipientIndex = "crm.miloapis.com/recipient-email"
	platformAccessUserIndex  = "crm.miloapis.com/platform-access-user"
	redeemedUserIndex        = "crm.miloapis.com/redeemed-user"
)

// ProvisionedCacheOptions limits the manager's cache of organizations,
// billing accounts, and billing arrangements to those CRM provisioned, so it
// doesn't hold every one on the platform.
func ProvisionedCacheOptions() map[client.Object]cache.ByObject {
	selector := labels.SelectorFromSet(labels.Set{managedByLabel: managedByValue})
	return map[client.Object]cache.ByObject{
		&resourcemanagerv1alpha1.Organization{}: {Label: selector},
		&billingv1alpha1.BillingAccount{}:       {Label: selector},
		&billingv1alpha1.BillingArrangement{}:   {Label: selector},
	}
}

// registerOnboardingIndexes registers all cache field indexes used by
// OnboardingReconciler for matching Users, invitations, and PlatformAccesses.
func registerOnboardingIndexes(ctx context.Context, mgr ctrl.Manager) error {
	indexer := mgr.GetFieldIndexer()
	if err := indexer.IndexField(ctx, &iamv1alpha1.User{}, userEmailIndex, func(obj client.Object) []string {
		return []string{emailKey(obj.(*iamv1alpha1.User).Spec.Email)}
	}); err != nil {
		return fmt.Errorf("indexing Users by email: %w", err)
	}
	if err := indexer.IndexField(ctx, &crmv1alpha1.OnboardingInvitation{}, invitationRecipientIndex, func(obj client.Object) []string {
		return []string{emailKey(obj.(*crmv1alpha1.OnboardingInvitation).Spec.RecipientEmail)}
	}); err != nil {
		return fmt.Errorf("indexing invitations by recipient email: %w", err)
	}
	if err := indexer.IndexField(ctx, &iamv1alpha1.PlatformAccess{}, platformAccessUserIndex, func(obj client.Object) []string {
		return []string{obj.(*iamv1alpha1.PlatformAccess).Spec.UserRef.Name}
	}); err != nil {
		return fmt.Errorf("indexing PlatformAccess by User: %w", err)
	}
	if err := indexer.IndexField(ctx, &crmv1alpha1.OnboardingInvitation{}, redeemedUserIndex, func(obj client.Object) []string {
		if ref := obj.(*crmv1alpha1.OnboardingInvitation).Status.RedeemedUserRef; ref != nil {
			return []string{ref.Name}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("indexing invitations by redeemer: %w", err)
	}
	return nil
}

// onboardingOfInvitation maps an OnboardingInvitation to its onboarding.
func onboardingOfInvitation(_ context.Context, obj client.Object) []reconcile.Request {
	invitation, ok := obj.(*crmv1alpha1.OnboardingInvitation)
	if !ok || invitation.Spec.OnboardingRef.Name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: invitation.Spec.OnboardingRef.Name}}}
}

// onboardingOfSubmission maps an OnboardingSubmission to its onboarding.
func onboardingOfSubmission(_ context.Context, obj client.Object) []reconcile.Request {
	submission, ok := obj.(*crmv1alpha1.OnboardingSubmission)
	if !ok || submission.Spec.OnboardingRef.Name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: submission.Spec.OnboardingRef.Name}}}
}

// onboardingOfAnnotation maps a resource CRM created for an onboarding (such
// as an Email or a provisioned organization) to the onboarding named in its
// annotation. Other resources map to nothing.
func onboardingOfAnnotation(_ context.Context, obj client.Object) []reconcile.Request {
	onboarding := obj.GetAnnotations()[onboardingAnnotation]
	if onboarding == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: onboarding}}}
}

// onboardingsOfUser maps a User to the onboardings with an invitation for
// their email, so a User signing up or verifying their email redeems it.
func onboardingsOfUser(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		user, ok := obj.(*iamv1alpha1.User)
		if !ok {
			return nil
		}
		invitations := &crmv1alpha1.OnboardingInvitationList{}
		if err := c.List(ctx, invitations, client.MatchingFields{invitationRecipientIndex: emailKey(user.Spec.Email)}); err != nil {
			log.FromContext(ctx).Error(err, "listing invitations for a User", "user", user.Name)
			return nil
		}
		return uniqueOnboardingRequests(invitations.Items)
	}
}

// onboardingsOfPlatformAccess maps a PlatformAccess to the onboardings with
// an invitation its User redeemed.
func onboardingsOfPlatformAccess(c client.Reader) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		access, ok := obj.(*iamv1alpha1.PlatformAccess)
		if !ok {
			return nil
		}
		invitations := &crmv1alpha1.OnboardingInvitationList{}
		if err := c.List(ctx, invitations, client.MatchingFields{redeemedUserIndex: access.Spec.UserRef.Name}); err != nil {
			log.FromContext(ctx).Error(err, "listing invitations redeemed by a User", "user", access.Spec.UserRef.Name)
			return nil
		}
		return uniqueOnboardingRequests(invitations.Items)
	}
}

func uniqueOnboardingRequests(invitations []crmv1alpha1.OnboardingInvitation) []reconcile.Request {
	seen := make(map[string]struct{}, len(invitations))
	var requests []reconcile.Request
	for i := range invitations {
		name := invitations[i].Spec.OnboardingRef.Name
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
	}
	return requests
}
