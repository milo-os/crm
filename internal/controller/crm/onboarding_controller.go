// SPDX-License-Identifier: AGPL-3.0-only

// Package crm holds the controllers for the crm.miloapis.com resources.
package crm

import (
	"context"
	"fmt"
	"sort"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Invitation condition types and reasons.
const (
	// ConditionRevoked is True on an invitation that no longer works; the
	// reason says why.
	ConditionRevoked = "Revoked"
	// ConditionExpired is True on an invitation that expired unredeemed.
	ConditionExpired = "Expired"
	// ConditionDelivered mirrors the Delivered condition of the invitation's
	// Email.
	ConditionDelivered = "Delivered"

	ReasonRevokedByStaff      = "RevokedByStaff"
	ReasonSuperseded          = "Superseded"
	ReasonOnboardingCancelled = "OnboardingCancelled"
	ReasonNotRedeemedInTime   = "NotRedeemedInTime"
	ReasonOnboardingSubmitted = "OnboardingSubmitted"
)

// onboardingRefField is the selectable field that lists an onboarding's
// invitations.
const onboardingRefField = "spec.onboardingRef.name"

// Annotations on the Emails CRM sends, naming the onboarding and invitation,
// so a change to an Email reconciles its onboarding. They are annotations,
// not labels, because a label value is limited to 63 characters and a CRM
// name can be longer.
const (
	onboardingAnnotation = "crm.miloapis.com/onboarding"
	invitationAnnotation = "crm.miloapis.com/invitation"
)

// OnboardingReconciler carries out what staff ask for on an onboarding. Staff
// send, resend, or replace by creating an OnboardingInvitation, revoke one with
// spec.revoked, and cancel the onboarding with spec.cancelled. Per onboarding,
// it:
//
//   - cancels it when staff set spec.cancelled, revoking every invitation;
//   - revokes invitations staff revoke, and expires those not redeemed in
//     time;
//   - makes the newest live invitation current and revokes the older ones;
//   - sends the current invitation: it locks the onboarding by moving it to
//     Invited, creates the invitation's submission seeded from the
//     onboarding, emails the recipient once, then marks the invitation Sent;
//   - mirrors the Email's delivery onto the current invitation;
//   - takes the submission as final once the customer submits it, and moves
//     the onboarding to Completing.
//
// Ending an invitation, by revoking or expiring it, deletes its submission
// and the customer's PolicyBinding. The RedemptionReconciler marks the current
// invitation redeemed; this reconciler then links the Person, grants access,
// and moves the onboarding to InProgress, so it alone creates and deletes the
// customer's binding.
type OnboardingReconciler struct {
	Client client.Client
	// APIReader reads invitations from the API server, not the cache, so an
	// invitation created a moment ago is never missed.
	APIReader client.Reader
	// InvitationTTL is how long a sent invitation can be redeemed.
	InvitationTTL time.Duration
	// AccessNamespace is where customers' PolicyBindings live.
	AccessNamespace string
	// CustomerRole is the role a redeemer is bound to on their submission,
	// in AccessNamespace.
	CustomerRole string
	// EmailNamespace is where invitation Emails are created.
	EmailNamespace string
	// InvitationEmailTemplate is the EmailTemplate invitations are sent with.
	InvitationEmailTemplate string
	// OnboardingURL is the portal page invitations link to; the submission's
	// name is appended.
	OnboardingURL string
	// now is the clock; nil means time.Now.
	now func() time.Time
}

// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=organizationonboardings/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardingsubmissions,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardingsubmissions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=policybindings,verbs=get;create;delete
// +kubebuilder:rbac:groups=iam.miloapis.com,resources=users,verbs=get;list;watch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people;companies,verbs=get
// +kubebuilder:rbac:groups=notification.miloapis.com,resources=emails,verbs=get;list;watch;create

// Reconcile returns every failure as an error, so it is retried with
// backoff; see "Reconcile errors" in CLAUDE.md.
func (r *OnboardingReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	onboarding := &crmv1alpha1.OrganizationOnboarding{}
	if err := r.Client.Get(ctx, req.NamespacedName, onboarding); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !onboarding.DeletionTimestamp.IsZero() || isFinished(onboarding) {
		return ctrl.Result{}, nil
	}

	invitations, err := r.invitationsOf(ctx, onboarding.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	now := r.clock()

	if onboarding.Spec.Cancelled {
		return ctrl.Result{}, r.cancel(ctx, onboarding, invitations, now)
	}

	// Revoke what staff revoked, and expire what wasn't redeemed in time.
	for _, invitation := range invitations {
		switch {
		case isEnded(invitation):
		case invitation.Spec.Revoked:
			revoke(invitation, ReasonRevokedByStaff, "Staff revoked the invitation.", now)
		case isOverdue(invitation, now):
			expire(invitation, now)
		}
	}

	// The newest live invitation is current, and the others are superseded;
	// unless the customer already submitted with one, which then stays
	// current: a replacement that arrives before CRM takes the submission as
	// final is revoked, and the submission is kept.
	live := liveInvitations(invitations)
	submitted, err := r.submittedInvitation(ctx, live)
	if err != nil {
		return ctrl.Result{}, err
	}
	var current *invitationState
	switch {
	case submitted != nil:
		current = submitted
		for _, other := range live {
			if other != submitted {
				revoke(other, ReasonOnboardingSubmitted, fmt.Sprintf("The customer already submitted with invitation %s.", submitted.Name), now)
			}
		}
	case len(live) > 0:
		current = live[0]
		for _, older := range live[1:] {
			revoke(older, ReasonSuperseded, fmt.Sprintf("Superseded by invitation %s.", current.Name), now)
		}
	}
	if err := r.saveInvitations(ctx, invitations); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.updateOnboarding(ctx, onboarding, current, now); err != nil {
		return ctrl.Result{}, err
	}
	if current == nil {
		return ctrl.Result{}, nil
	}

	if needsSending(current) {
		if err := r.send(ctx, onboarding, current, now); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.syncDelivery(ctx, current); err != nil {
		return ctrl.Result{}, err
	}
	// A redeemed invitation always names its redeemer; without one there is
	// no User to grant access to or record as the submitter.
	if current.Status.Phase == crmv1alpha1.InvitationPhaseRedeemed && current.Status.RedeemedUserRef != nil {
		if err := r.finishRedemption(ctx, onboarding, current); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.acceptSubmission(ctx, onboarding, current, now); err != nil {
			return ctrl.Result{}, err
		}
	}
	return requeueAtExpiry(current, now), nil
}

// cancel revokes every live invitation and moves the onboarding to
// Cancelled, which is final.
func (r *OnboardingReconciler) cancel(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, invitations []*invitationState, now time.Time) error {
	for _, invitation := range invitations {
		if !isEnded(invitation) {
			revoke(invitation, ReasonOnboardingCancelled, "The onboarding was cancelled.", now)
		}
	}
	if err := r.saveInvitations(ctx, invitations); err != nil {
		return err
	}
	onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseCancelled
	onboarding.Status.CurrentInvitationRef = nil
	onboarding.Status.ObservedGeneration = onboarding.Generation
	if err := r.Client.Status().Update(ctx, onboarding); err != nil {
		return fmt.Errorf("cancelling onboarding: %w", err)
	}
	log.FromContext(ctx).Info("cancelled onboarding")
	return nil
}

// updateOnboarding records the current invitation. When the current
// invitation is about to be sent, it also locks the onboarding by moving it
// to Invited, and on the onboarding's first send with Invoice
// billing, records the inviter as who authorized invoicing. It runs before
// the submission is seeded, so no change to the onboarding can slip in
// between.
func (r *OnboardingReconciler) updateOnboarding(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState, now time.Time) error {
	before := onboarding.Status.DeepCopy()

	onboarding.Status.CurrentInvitationRef = nil
	if current != nil {
		onboarding.Status.CurrentInvitationRef = &crmv1alpha1.OnboardingInvitationReference{Name: current.Name}
	}
	if current != nil && needsSending(current) {
		// A new invitation waits to be redeemed, including one that replaces
		// a recipient who had already started.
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
	onboarding.Status.ObservedGeneration = onboarding.Generation

	if equality.Semantic.DeepEqual(before, &onboarding.Status) {
		return nil
	}
	if err := r.Client.Status().Update(ctx, onboarding); err != nil {
		return fmt.Errorf("updating onboarding status: %w", err)
	}
	return nil
}

// send creates the current invitation's submission, emails the recipient,
// and marks the invitation Sent with its expiry.
func (r *OnboardingReconciler) send(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState, now time.Time) error {
	if err := r.ensureSubmission(ctx, onboarding, current); err != nil {
		return err
	}
	expiresAt := now.Add(r.InvitationTTL)
	if err := r.ensureEmail(ctx, onboarding, current.OnboardingInvitation, expiresAt); err != nil {
		return err
	}

	current.Status.Phase = crmv1alpha1.InvitationPhaseSent
	current.Status.SentTime = ptrTime(now)
	current.Status.ExpiresAt = ptrTime(expiresAt)
	current.Status.ObservedGeneration = current.Generation
	if err := r.Client.Status().Update(ctx, current.OnboardingInvitation); err != nil {
		return fmt.Errorf("marking invitation %s sent: %w", current.Name, err)
	}
	log.FromContext(ctx).Info("sent invitation", "invitation", current.Name)
	return nil
}

// ensureSubmission creates the invitation's submission if it doesn't exist,
// and records the terms in its status.
func (r *OnboardingReconciler) ensureSubmission(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) error {
	submission := &crmv1alpha1.OnboardingSubmission{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission)
	switch {
	case apierrors.IsNotFound(err):
		if submission, err = r.createSubmission(ctx, onboarding, current); err != nil {
			return err
		}
	case err != nil:
		return fmt.Errorf("reading submission %s: %w", current.Name, err)
	}
	return r.recordTerms(ctx, onboarding, submission)
}

// createSubmission creates the invitation's submission, seeded with the
// details the customer completes from the onboarding.
func (r *OnboardingReconciler) createSubmission(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, current *invitationState) (*crmv1alpha1.OnboardingSubmission, error) {
	submission := &crmv1alpha1.OnboardingSubmission{
		ObjectMeta: metav1.ObjectMeta{Name: current.Name},
		Spec: crmv1alpha1.OnboardingSubmissionSpec{
			OnboardingRef:       crmv1alpha1.OrganizationOnboardingReference{Name: onboarding.Name},
			InvitationRef:       crmv1alpha1.OnboardingInvitationReference{Name: current.Name},
			OrganizationDetails: onboarding.Spec.OrganizationDetails.DeepCopy(),
			Billing:             onboarding.Spec.Billing.OnboardingBillingDetails.DeepCopy(),
		},
	}
	// CRM's defaulting webhook sets the same owner; setting it here keeps the
	// submission owned even where the webhook doesn't run.
	if err := controllerutil.SetOwnerReference(current.OnboardingInvitation, submission, r.Client.Scheme()); err != nil {
		return nil, err
	}
	if err := r.Client.Create(ctx, submission); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("creating submission %s: %w", submission.Name, err)
		}
		if err := r.APIReader.Get(ctx, types.NamespacedName{Name: current.Name}, submission); err != nil {
			return nil, fmt.Errorf("reading submission %s: %w", current.Name, err)
		}
	}
	return submission, nil
}

// recordTerms copies the terms staff agreed into the submission's status:
// the Company, the billing terms, and who authorized Invoice billing. The
// onboarding is locked by now, so they never change afterwards.
func (r *OnboardingReconciler) recordTerms(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, submission *crmv1alpha1.OnboardingSubmission) error {
	terms := &crmv1alpha1.OnboardingSubmissionTerms{
		CompanyRef:           onboarding.Spec.CompanyRef,
		Billing:              onboarding.Spec.Billing.OnboardingBillingTerms,
		InvoiceAuthorization: onboarding.Status.InvoiceAuthorization.DeepCopy(),
	}
	if equality.Semantic.DeepEqual(submission.Status.Terms, terms) {
		return nil
	}
	submission.Status.Terms = terms
	submission.Status.ObservedGeneration = submission.Generation
	if err := r.Client.Status().Update(ctx, submission); err != nil {
		return fmt.Errorf("recording the terms of submission %s: %w", submission.Name, err)
	}
	return nil
}

// submittedInvitation returns the live, redeemed invitation whose submission
// the customer submitted, or nil. Only the current invitation's submission can
// be changed, so there is at most one. It remembers each submission it reads,
// so ending that invitation only deletes the version it checked.
func (r *OnboardingReconciler) submittedInvitation(ctx context.Context, live []*invitationState) (*invitationState, error) {
	for _, invitation := range live {
		if invitation.Status.Phase != crmv1alpha1.InvitationPhaseRedeemed || invitation.Status.RedeemedUserRef == nil {
			continue
		}
		submission := &crmv1alpha1.OnboardingSubmission{}
		err := r.APIReader.Get(ctx, types.NamespacedName{Name: invitation.Name}, submission)
		switch {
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

// saveInvitations writes the status of every invitation this pass changed.
// Every one it changed has ended, so it also deletes their submission and
// PolicyBinding. The submission goes first: if it changed since CRM checked
// it, the delete is refused and nothing else is touched, so the next pass
// decides again with the submission as it is now.
func (r *OnboardingReconciler) saveInvitations(ctx context.Context, invitations []*invitationState) error {
	for _, invitation := range invitations {
		if !invitation.changed {
			continue
		}
		if err := r.deleteSubmission(ctx, invitation); err != nil {
			return err
		}
		if err := r.deleteBinding(ctx, invitation.OnboardingInvitation); err != nil {
			return err
		}
		if err := r.Client.Status().Update(ctx, invitation.OnboardingInvitation); err != nil {
			return fmt.Errorf("updating invitation %s status: %w", invitation.Name, err)
		}
		invitation.changed = false
		log.FromContext(ctx).Info("ended invitation", "invitation", invitation.Name, "phase", invitation.Status.Phase)
	}
	return nil
}

// deleteBinding deletes the customer's PolicyBinding for an invitation, if
// there is one.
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

// deleteSubmission deletes an invitation's submission, if there is one. If
// CRM read it in this pass, it deletes only that version: a submission the
// customer changed since, for example by submitting it, makes the delete fail
// with a conflict, and the error makes CRM reconcile again and keep it.
func (r *OnboardingReconciler) deleteSubmission(ctx context.Context, invitation *invitationState) error {
	submission := &crmv1alpha1.OnboardingSubmission{ObjectMeta: metav1.ObjectMeta{Name: invitation.Name}}
	var opts []client.DeleteOption
	if checked := invitation.submission; checked != nil {
		opts = append(opts, client.Preconditions{UID: &checked.UID, ResourceVersion: &checked.ResourceVersion})
	}
	err := r.Client.Delete(ctx, submission, opts...)
	switch {
	case err == nil, apierrors.IsNotFound(err):
		return nil
	case apierrors.IsConflict(err):
		return fmt.Errorf("submission %s changed since CRM checked it; deciding again: %w", submission.Name, err)
	}
	return fmt.Errorf("deleting submission %s: %w", submission.Name, err)
}

// BindingName is the name of the PolicyBinding that gives an invitation's
// redeemer access to its submission: one per invitation, named after its
// UID.
func BindingName(invitation *crmv1alpha1.OnboardingInvitation) string {
	return "crm-onboarding-" + string(invitation.UID)
}

// invitationsOf lists an onboarding's invitations from the API server.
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

func (r *OnboardingReconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// SetupWithManager registers the controller. It reconciles an onboarding
// whenever it, one of its invitations or submissions, or an invitation Email
// changes.
func (r *OnboardingReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("organizationonboarding").
		For(&crmv1alpha1.OrganizationOnboarding{}).
		Watches(&crmv1alpha1.OnboardingInvitation{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, obj client.Object) []reconcile.Request {
				invitation, ok := obj.(*crmv1alpha1.OnboardingInvitation)
				if !ok {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: invitation.Spec.OnboardingRef.Name}}}
			})).
		Watches(&crmv1alpha1.OnboardingSubmission{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, obj client.Object) []reconcile.Request {
				submission, ok := obj.(*crmv1alpha1.OnboardingSubmission)
				if !ok {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: submission.Spec.OnboardingRef.Name}}}
			})).
		Watches(&notificationv1alpha1.Email{}, handler.EnqueueRequestsFromMapFunc(onboardingOfAnnotation)).
		Complete(r)
}

// onboardingOfAnnotation maps a resource CRM created for an onboarding, such
// as an Email or a provisioned organization, to the onboarding named in its
// annotation. Other resources map to nothing.
func onboardingOfAnnotation(_ context.Context, obj client.Object) []reconcile.Request {
	onboarding := obj.GetAnnotations()[onboardingAnnotation]
	if onboarding == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: onboarding}}}
}

// invitationState is an invitation read in this pass, and whether the pass
// changed its status.
type invitationState struct {
	*crmv1alpha1.OnboardingInvitation
	changed bool
	// submission is its submission as CRM read it in this pass, if it did.
	// Deleting the submission is conditional on that version, so a submit
	// that lands after CRM checked it is never deleted.
	submission *crmv1alpha1.OnboardingSubmission
}

// isFinished reports an onboarding the invitation controller no longer
// touches: submitted, complete, or cancelled.
func isFinished(onboarding *crmv1alpha1.OrganizationOnboarding) bool {
	switch onboarding.Status.Phase {
	case crmv1alpha1.OnboardingPhaseCompleting, crmv1alpha1.OnboardingPhaseComplete, crmv1alpha1.OnboardingPhaseCancelled:
		return true
	}
	return false
}

// isEnded reports an invitation that no longer works.
func isEnded(invitation *invitationState) bool {
	return invitation.Status.Phase == crmv1alpha1.InvitationPhaseRevoked ||
		invitation.Status.Phase == crmv1alpha1.InvitationPhaseExpired
}

// needsSending reports an invitation CRM hasn't sent yet.
func needsSending(invitation *invitationState) bool {
	return invitation.Status.Phase == "" || invitation.Status.Phase == crmv1alpha1.InvitationPhasePending
}

// isOverdue reports a sent, unredeemed invitation past its expiry.
func isOverdue(invitation *invitationState, now time.Time) bool {
	return invitation.Status.Phase == crmv1alpha1.InvitationPhaseSent &&
		invitation.Status.ExpiresAt != nil && !now.Before(invitation.Status.ExpiresAt.Time)
}

// liveInvitations returns the invitations that still work, newest first.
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

// sortNewestFirst orders invitations by creation time, newest first.
// Creation times have one-second precision, so ties are ordered by name,
// which always gives the same result.
func sortNewestFirst(invitations []*invitationState) {
	sort.SliceStable(invitations, func(i, j int) bool {
		a, b := invitations[i].CreationTimestamp, invitations[j].CreationTimestamp
		if !a.Equal(&b) {
			return b.Before(&a)
		}
		return invitations[i].Name > invitations[j].Name
	})
}

// revoke marks an invitation Revoked, saying why.
func revoke(invitation *invitationState, reason, message string, now time.Time) {
	invitation.Status.Phase = crmv1alpha1.InvitationPhaseRevoked
	apimeta.SetStatusCondition(&invitation.Status.Conditions, metav1.Condition{
		Type:               ConditionRevoked,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: invitation.Generation,
		LastTransitionTime: metav1.NewTime(now),
		Reason:             reason,
		Message:            message,
	})
	invitation.Status.ObservedGeneration = invitation.Generation
	invitation.changed = true
}

// expire marks an invitation Expired.
func expire(invitation *invitationState, now time.Time) {
	invitation.Status.Phase = crmv1alpha1.InvitationPhaseExpired
	apimeta.SetStatusCondition(&invitation.Status.Conditions, metav1.Condition{
		Type:               ConditionExpired,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: invitation.Generation,
		LastTransitionTime: metav1.NewTime(now),
		Reason:             ReasonNotRedeemedInTime,
		Message:            "The invitation wasn't redeemed before it expired.",
	})
	invitation.Status.ObservedGeneration = invitation.Generation
	invitation.changed = true
}

// requeueAtExpiry asks to be called again when a sent invitation expires.
func requeueAtExpiry(invitation *invitationState, now time.Time) ctrl.Result {
	if invitation.Status.Phase != crmv1alpha1.InvitationPhaseSent || invitation.Status.ExpiresAt == nil {
		return ctrl.Result{}
	}
	return ctrl.Result{RequeueAfter: invitation.Status.ExpiresAt.Sub(now) + time.Second}
}

func ptrTime(t time.Time) *metav1.Time {
	mt := metav1.NewTime(t)
	return &mt
}
