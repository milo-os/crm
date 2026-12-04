// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Indexes in the manager's cache, matching a PlatformAccess to the
// invitations its User redeemed.
const (
	platformAccessUserIndex = "crm.miloapis.com/platform-access-user"
	redeemedUserIndex       = "crm.miloapis.com/redeemed-user"
)

// PlatformAccessReconciler approves the platform access of the User who
// redeemed an onboarding's current invitation, so they can use the platform
// to complete it. Staff sending the invitation approves a Pending User; it
// never overrides a decision. A Rejected or Suspended User is left as the
// fraud system or an admin set them, and the onboarding waits until someone
// on the platform side approves them. An Approved User is left unchanged.
//
// Milo's fraud system creates each User's PlatformAccess, maybe after CRM
// redeems the invitation. So CRM waits for it to exist and watches it, and
// approves it whenever it is Pending, while the onboarding is InProgress or
// Completing. While InProgress it also reports the access on the
// onboarding's PlatformAccessReady, which provisioning reports from
// Completing on. Once the onboarding is complete, or the invitation ends, CRM
// stops: later changes to the User's access belong to the platform's own
// lifecycle.
type PlatformAccessReconciler struct {
	Client client.Client
}

// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings/status,verbs=get;update
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations,verbs=get;list;watch
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=platformaccesses,verbs=get;list;watch;update

// Reconcile returns every failure as an error, so it is retried with
// backoff; see "Reconcile errors" in CLAUDE.md.
func (r *PlatformAccessReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	onboarding := &crmv1alpha1.OrganizationOnboarding{}
	if err := r.Client.Get(ctx, req.NamespacedName, onboarding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := onboarding.Status.DeepCopy()
	user, err := r.redeemer(ctx, onboarding)
	if err != nil {
		return ctrl.Result{}, err
	}
	if user == "" {
		// A replaced invitation sends the onboarding back to Invited; the
		// previous redeemer's access no longer says anything about it.
		switch onboarding.Status.Phase {
		case "", crmv1alpha1.OnboardingPhaseDraft, crmv1alpha1.OnboardingPhaseInvited:
			apimeta.RemoveStatusCondition(&onboarding.Status.Conditions, ConditionPlatformAccessReady)
		}
		return ctrl.Result{}, r.updateStatus(ctx, onboarding, before)
	}

	accesses, err := platformAccessesOf(ctx, r.Client, user)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(accesses) == 0 {
		// The fraud system hasn't created it yet; its watch brings CRM back.
		log.FromContext(ctx).Info("waiting for the redeemer's PlatformAccess", "user", user)
	}
	for i := range accesses {
		access := &accesses[i]
		switch access.Spec.State {
		case iamv1alpha1.PlatformAccessStatePending:
		case iamv1alpha1.PlatformAccessStateApproved:
			continue
		default:
			// A rejection or suspension is the platform's decision; CRM
			// never overrides it. The onboarding waits until it is approved.
			log.FromContext(ctx).Info("leaving the redeemer's platform access as the platform set it",
				"user", user, "platformAccess", access.Name, "state", access.Spec.State)
			continue
		}
		access.Spec.State = iamv1alpha1.PlatformAccessStateApproved
		access.Spec.Reason = fmt.Sprintf("Approved by CRM: invited by staff to complete onboarding %s.", onboarding.Name)
		if err := r.Client.Update(ctx, access); err != nil {
			return ctrl.Result{}, fmt.Errorf("approving PlatformAccess %s: %w", access.Name, err)
		}
		log.FromContext(ctx).Info("approved platform access", "user", user, "platformAccess", access.Name)
	}

	// Before the customer submits, nothing else reports their access, so a
	// rejection shows on the onboarding as soon as it happens. From
	// Completing on, provisioning reports it.
	if onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseInProgress {
		setPlatformAccessReady(onboarding, user, accesses)
	}
	return ctrl.Result{}, r.updateStatus(ctx, onboarding, before)
}

// updateStatus writes the onboarding's status if it changed from before.
func (r *PlatformAccessReconciler) updateStatus(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, before *crmv1alpha1.OrganizationOnboardingStatus) error {
	if equality.Semantic.DeepEqual(before, &onboarding.Status) {
		return nil
	}
	if err := r.Client.Status().Update(ctx, onboarding); err != nil {
		return fmt.Errorf("updating onboarding status: %w", err)
	}
	return nil
}

// redeemer is the User whose platform access CRM looks after: the one who
// redeemed the onboarding's current invitation, while the onboarding is
// InProgress or Completing and not cancelled or being deleted. CRM approves
// their access while it is Pending and reports it on the onboarding. It is
// empty otherwise, including when the invitation is gone or not redeemed.
func (r *PlatformAccessReconciler) redeemer(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) (string, error) {
	ref := onboarding.Status.CurrentInvitationRef
	if !onboarding.DeletionTimestamp.IsZero() || ref == nil || onboarding.Spec.Cancelled {
		return "", nil
	}
	switch onboarding.Status.Phase {
	case crmv1alpha1.OnboardingPhaseInProgress, crmv1alpha1.OnboardingPhaseCompleting:
	default:
		return "", nil
	}
	invitation := &crmv1alpha1.OnboardingInvitation{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: ref.Name}, invitation); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	if invitation.Status.Phase != crmv1alpha1.InvitationPhaseRedeemed || invitation.Status.RedeemedUserRef == nil {
		return "", nil
	}
	return invitation.Status.RedeemedUserRef.Name, nil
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
}

// indexPlatformAccess indexes PlatformAccess by User and invitations by
// their redeemer, so a PlatformAccess can be matched to its onboardings.
func indexPlatformAccess(ctx context.Context, mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, &iamv1alpha1.PlatformAccess{}, platformAccessUserIndex, func(obj client.Object) []string {
		return []string{obj.(*iamv1alpha1.PlatformAccess).Spec.UserRef.Name}
	}); err != nil {
		return fmt.Errorf("indexing PlatformAccess by User: %w", err)
	}
	if err := mgr.GetFieldIndexer().IndexField(ctx, &crmv1alpha1.OnboardingInvitation{}, redeemedUserIndex, func(obj client.Object) []string {
		if ref := obj.(*crmv1alpha1.OnboardingInvitation).Status.RedeemedUserRef; ref != nil {
			return []string{ref.Name}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("indexing invitations by redeemer: %w", err)
	}
	return nil
}

// SetupWithManager registers the indexes and the controller. It reconciles
// an onboarding when it or one of its invitations changes, or when the
// PlatformAccess of a User who redeemed one of its invitations does,
// including when the fraud system creates it.
func (r *PlatformAccessReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := indexPlatformAccess(context.Background(), mgr); err != nil {
		return fmt.Errorf("platform access: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("platformaccess").
		For(&crmv1alpha1.OrganizationOnboarding{}).
		Watches(&crmv1alpha1.OnboardingInvitation{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, obj client.Object) []reconcile.Request {
				invitation, ok := obj.(*crmv1alpha1.OnboardingInvitation)
				if !ok {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: invitation.Spec.OnboardingRef.Name}}}
			})).
		Watches(&iamv1alpha1.PlatformAccess{}, handler.EnqueueRequestsFromMapFunc(onboardingsOfPlatformAccess(mgr.GetClient()))).
		Complete(r)
}
