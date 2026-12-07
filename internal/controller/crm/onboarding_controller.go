// SPDX-License-Identifier: AGPL-3.0-only

// Package crm holds the controllers for the crm.miloapis.com resources.
package crm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// OnboardingReconciler takes an OrganizationOnboarding from the invitation
// staff send to an organization the customer can use. What it does depends
// on the onboarding's phase:
//
//   - Draft, Invited, and InProgress (onboarding_active.go): CRM keeps one
//     current invitation (onboarding_invitations.go) and emails it
//     (onboarding_invitation_email.go) with a submission for the customer to
//     fill in (onboarding_submission.go). When a verified User has the
//     recipient email, CRM redeems it (onboarding_redemption.go): it links
//     the Person, gives the User access to their submission
//     (onboarding_access.go), and approves their Pending PlatformAccess
//     (onboarding_platform_access.go). When the customer submits, CRM takes
//     the submission as final and moves to Completing.
//   - Completing (onboarding_provisioning.go): CRM sets up the organization,
//     its first administrator, the billing account, and, for Invoice, the
//     billing arrangement. Once those and the submitter's platform access are
//     ready, it moves to Complete (onboarding_completion.go).
//   - Complete (onboarding_completion.go): CRM emails the Opportunity owner,
//     once.
//   - Cancelled: CRM does nothing more.
//
// Each pass reads the onboarding, does what its phase needs, and saves the
// onboarding's status once at the end if it changed, even when the pass
// failed, so its conditions say why. Every step is safe to repeat: what CRM
// creates has a stable name, so a retry finds what an earlier pass created
// instead of making another. Every failure is returned as an error and
// retried with backoff; see "Reconcile errors" in CLAUDE.md.
type OnboardingReconciler struct {
	// Client reads from the manager's cache and writes to the API server.
	Client client.Client
	// APIReader reads from the API server directly, for what CRM must see
	// the moment it changes: invitations and submissions, which the customer
	// and staff write concurrently, and resources the cache doesn't hold.
	APIReader client.Reader

	// InvitationTTL is how long a sent invitation can be redeemed.
	InvitationTTL time.Duration
	// AccessNamespace is where customers' PolicyBindings are created, next
	// to CustomerRole.
	AccessNamespace string
	// CustomerRole is the role a redeemer is bound to, on their submission
	// only.
	CustomerRole string
	// EmailNamespace is where invitation and completion Emails are created.
	EmailNamespace string
	// InvitationEmailTemplate is the EmailTemplate invitations are sent with.
	InvitationEmailTemplate string
	// OnboardingURL is the cloud portal page an invitation links to.
	OnboardingURL string

	// OwnerRole and OwnerRoleNamespace are the Milo role that makes the
	// submitter the organization's first administrator.
	OwnerRole          string
	OwnerRoleNamespace string
	// CompletionEmailTemplate is the EmailTemplate that tells the
	// Opportunity owner an onboarding completed.
	CompletionEmailTemplate string
	// StaffPortalURL is the staff portal's base URL, for the completion
	// email's link to the organization.
	StaffPortalURL string

	// now is time.Now, overridden in tests.
	now func() time.Time
}

// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardingsubmissions,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardingsubmissions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=companies,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=opportunities,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people,verbs=get
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=policybindings,verbs=get;create;delete
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=users,verbs=get;list;watch
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=platformaccesses,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=notification.miloapis.com,resources=emails,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=resourcemanager.miloapis.com,resources=organizations,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=resourcemanager.miloapis.com,resources=organizationmemberships,verbs=get;create;update
// +kubebuilder:rbac:groups=billing.miloapis.com,resources=billingaccounts;billingarrangements,verbs=get;list;watch;create;patch

// Reconcile moves an onboarding forward from its current phase.
func (r *OnboardingReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	onboarding := &crmv1alpha1.OrganizationOnboarding{}
	if err := r.Client.Get(ctx, req.NamespacedName, onboarding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !onboarding.DeletionTimestamp.IsZero() || onboarding.Status.Phase == crmv1alpha1.OnboardingPhaseCancelled {
		return ctrl.Result{}, nil
	}

	saved := onboarding.Status.DeepCopy()

	var result ctrl.Result
	var err error
	switch onboarding.Status.Phase {
	case crmv1alpha1.OnboardingPhaseCompleting:
		result, err = r.reconcileCompleting(ctx, onboarding)
	case crmv1alpha1.OnboardingPhaseComplete:
		err = r.reconcileComplete(ctx, onboarding)
	default:
		result, err = r.reconcileActive(ctx, onboarding, saved)
	}

	if saveErr := r.saveStatus(ctx, onboarding, saved); saveErr != nil {
		return ctrl.Result{}, errors.Join(err, saveErr)
	}
	return result, err
}

// saveStatus writes the onboarding's status if it changed since saved, and
// updates saved to match.
func (r *OnboardingReconciler) saveStatus(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, saved *crmv1alpha1.OrganizationOnboardingStatus) error {
	if equality.Semantic.DeepEqual(saved, &onboarding.Status) {
		return nil
	}
	if err := r.Client.Status().Update(ctx, onboarding); err != nil {
		return fmt.Errorf("updating onboarding status: %w", err)
	}
	*saved = *onboarding.Status.DeepCopy()
	return nil
}

// setOnboardingCondition sets a condition on the onboarding, observed at its
// current generation.
func setOnboardingCondition(onboarding *crmv1alpha1.OrganizationOnboarding, condition string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&onboarding.Status.Conditions, metav1.Condition{
		Type:               condition,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: onboarding.Generation,
	})
}

func (r *OnboardingReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// SetupWithManager registers the cache indexes and the controller. An
// onboarding is reconciled when it changes, and when anything it waits for
// does: its invitations and submissions, the Emails CRM sent for it, a User
// who could redeem its invitation, that User's PlatformAccess, and the
// organization and billing resources CRM provisioned for it.
func (r *OnboardingReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := registerOnboardingIndexes(context.Background(), mgr); err != nil {
		return fmt.Errorf("onboarding indexes: %w", err)
	}
	c := mgr.GetClient()
	return ctrl.NewControllerManagedBy(mgr).
		Named("organizationonboarding").
		For(&crmv1alpha1.OrganizationOnboarding{}).
		Watches(&crmv1alpha1.OnboardingInvitation{}, handler.EnqueueRequestsFromMapFunc(onboardingOfInvitation)).
		Watches(&crmv1alpha1.OnboardingSubmission{}, handler.EnqueueRequestsFromMapFunc(onboardingOfSubmission)).
		Watches(&notificationv1alpha1.Email{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Watches(&iamv1alpha1.User{}, handler.EnqueueRequestsFromMapFunc(onboardingsOfUser(c))).
		Watches(&iamv1alpha1.PlatformAccess{}, handler.EnqueueRequestsFromMapFunc(onboardingsOfPlatformAccess(c))).
		Watches(&resourcemanagerv1alpha1.Organization{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Watches(&billingv1alpha1.BillingAccount{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Watches(&billingv1alpha1.BillingArrangement{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Complete(r)
}
