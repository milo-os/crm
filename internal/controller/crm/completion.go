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
	"sigs.k8s.io/controller-runtime/pkg/log"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"
	resourcemanagerv1alpha1 "go.miloapis.com/milo/pkg/apis/resourcemanager/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Completion condition types and reasons.
const (
	// ConditionAdministratorReady is True once the submitter's
	// OrganizationMembership has the owner role.
	ConditionAdministratorReady = "AdministratorReady"
	// ConditionPlatformAccessReady is True once the submitter's
	// PlatformAccess is Approved.
	ConditionPlatformAccessReady = "PlatformAccessReady"
	// ConditionOwnerNotified mirrors the delivery of the Opportunity owner's
	// completion email.
	ConditionOwnerNotified = "OwnerNotified"

	ReasonWaitingForPlatformAccess = "WaitingForPlatformAccess"
	ReasonPlatformAccessDenied     = "PlatformAccessDenied"
	ReasonApproved                 = "Approved"
	ReasonSending                  = "Sending"
	ReasonOwnerNotFound            = "OwnerNotFound"
)

// MembershipName is the OrganizationMembership that makes a User an
// organization's member, following Milo's own naming, in the organization's
// namespace.
func MembershipName(user string) string {
	return "member-" + user
}

// CompletionEmailName is the Email that tells the Opportunity owner an
// onboarding completed: one per onboarding, named after its UID, so it is
// sent at most once.
func CompletionEmailName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "crm-onboarding-completed-" + string(onboarding.UID)
}

// administrator makes the submitter the organization's first administrator:
// it creates their membership with Milo's owner role, or adds the role to the
// membership they have. CRM doesn't wait for Milo to apply the role; Milo's
// membership controller does that on its own.
func (r *ProvisioningReconciler) administrator(ctx context.Context, p *provisioning) error {
	organization := p.onboarding.Status.OrganizationRef.Name
	user := p.onboarding.Status.Submission.SubmittedBy.Name
	key := types.NamespacedName{Namespace: resourcemanagerv1alpha1.OrganizationNamespace(organization), Name: MembershipName(user)}
	owner := resourcemanagerv1alpha1.RoleReference{Name: r.OwnerRole, Namespace: r.OwnerRoleNamespace}

	membership := &resourcemanagerv1alpha1.OrganizationMembership{}
	err := r.APIReader.Get(ctx, key, membership)
	switch {
	case apierrors.IsNotFound(err):
		labels, annotations := provenance(p.onboarding)
		membership = &resourcemanagerv1alpha1.OrganizationMembership{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Labels: labels, Annotations: annotations},
			Spec: resourcemanagerv1alpha1.OrganizationMembershipSpec{
				OrganizationRef: resourcemanagerv1alpha1.OrganizationReference{Name: organization},
				UserRef:         resourcemanagerv1alpha1.MemberReference{Name: user},
				Roles:           []resourcemanagerv1alpha1.RoleReference{owner},
			},
		}
		if err := r.Client.Create(ctx, membership); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("OrganizationMembership %s was created meanwhile; checking it again: %w", key.Name, err)
			}
			return p.failed(ConditionAdministratorReady, fmt.Sprintf("OrganizationMembership %s", key.Name), err)
		}
		log.FromContext(ctx).Info("made the submitter the organization's administrator", "membership", key.Name)
	case err != nil:
		return fmt.Errorf("reading OrganizationMembership %s: %w", key.Name, err)
	case !hasRole(membership.Spec.Roles, owner):
		// The membership exists, but not as an owner: add the role, and
		// keep the rest.
		membership.Spec.Roles = append(membership.Spec.Roles, owner)
		if err := r.Client.Update(ctx, membership); err != nil {
			return p.failed(ConditionAdministratorReady, fmt.Sprintf("OrganizationMembership %s", key.Name), err)
		}
	}

	p.set(ConditionAdministratorReady, metav1.ConditionTrue, ReasonReady,
		fmt.Sprintf("User %s is an administrator of organization %s.", user, organization))
	return nil
}

func hasRole(roles []resourcemanagerv1alpha1.RoleReference, role resourcemanagerv1alpha1.RoleReference) bool {
	for _, r := range roles {
		if r.Name == role.Name && r.Namespace == role.Namespace {
			return true
		}
	}
	return false
}

// platformAccess reports whether the submitter's PlatformAccess is Approved.
// The PlatformAccessReconciler approves it; this only reads it.
func (r *ProvisioningReconciler) platformAccess(ctx context.Context, p *provisioning) error {
	user := p.onboarding.Status.Submission.SubmittedBy.Name
	accesses, err := platformAccessesOf(ctx, r.Client, user)
	if err != nil {
		return err
	}
	setPlatformAccessReady(p.onboarding, user, accesses)
	return nil
}

// setPlatformAccessReady reports the User's PlatformAccess on the
// onboarding's PlatformAccessReady. The PlatformAccessReconciler reports it
// while the onboarding is InProgress, and provisioning from Completing on,
// so it is the same condition whichever writes it.
func setPlatformAccessReady(onboarding *crmv1alpha1.OrganizationOnboarding, user string, accesses []iamv1alpha1.PlatformAccess) {
	switch {
	case len(accesses) == 0:
		setCondition(onboarding, ConditionPlatformAccessReady, metav1.ConditionFalse, ReasonWaitingForPlatformAccess,
			fmt.Sprintf("Waiting for the platform to create the PlatformAccess of User %s.", user))
	case accesses[0].Spec.State == iamv1alpha1.PlatformAccessStatePending:
		setCondition(onboarding, ConditionPlatformAccessReady, metav1.ConditionFalse, ReasonWaitingForPlatformAccess,
			fmt.Sprintf("The PlatformAccess of User %s is Pending; CRM is approving it.", user))
	case accesses[0].Spec.State != iamv1alpha1.PlatformAccessStateApproved:
		setCondition(onboarding, ConditionPlatformAccessReady, metav1.ConditionFalse, ReasonPlatformAccessDenied,
			fmt.Sprintf("The PlatformAccess of User %s is %s; CRM leaves that decision to the platform, and the onboarding waits until it is Approved.", user, accesses[0].Spec.State))
	default:
		setCondition(onboarding, ConditionPlatformAccessReady, metav1.ConditionTrue, ReasonApproved,
			fmt.Sprintf("User %s can use the platform.", user))
	}
}

// readyToComplete reports whether everything the onboarding sets up is
// ready: the organization, the billing account and, for Invoice, its
// arrangement, payment, the submitter's platform access, and their
// membership.
func (p *provisioning) readyToComplete() bool {
	required := []string{
		ConditionOrganizationReady,
		ConditionAdministratorReady,
		ConditionBillingAccountReady,
		ConditionPaymentReady,
		ConditionPlatformAccessReady,
	}
	if p.invoice() {
		required = append(required, ConditionBillingArrangementReady)
	}
	for _, condition := range required {
		if !apimeta.IsStatusConditionTrue(p.onboarding.Status.Conditions, condition) {
			return false
		}
	}
	return true
}

// complete deletes the customer's binding to their submission, now that they
// administer the organization, and moves the onboarding to Complete. CRM
// only asks for the delete; it doesn't watch the binding. It deletes first
// because once the onboarding is Complete, CRM no longer reconciles it.
func (r *ProvisioningReconciler) complete(ctx context.Context, p *provisioning, now time.Time) error {
	invitation := &crmv1alpha1.OnboardingInvitation{}
	err := r.Client.Get(ctx, types.NamespacedName{Name: p.submission.Spec.InvitationRef.Name}, invitation)
	switch {
	case apierrors.IsNotFound(err):
		// Without the invitation there is no binding left to delete.
	case err != nil:
		return fmt.Errorf("reading invitation %s: %w", p.submission.Spec.InvitationRef.Name, err)
	default:
		binding := &iamv1alpha1.PolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: BindingName(invitation), Namespace: r.AccessNamespace}}
		if err := r.Client.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting PolicyBinding %s: %w", binding.Name, err)
		}
	}

	p.onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseComplete
	p.onboarding.Status.CompletionTime = &metav1.Time{Time: now}
	log.FromContext(ctx).Info("onboarding complete", "organization", p.onboarding.Status.OrganizationRef.Name)
	return nil
}

// notifyOwner emails the Opportunity owner that the onboarding completed,
// once, and mirrors the email's delivery on OwnerNotified. It runs only after
// the onboarding is Complete, so a failed email never reverses completion.
func (r *ProvisioningReconciler) notifyOwner(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) error {
	key := types.NamespacedName{Namespace: r.EmailNamespace, Name: CompletionEmailName(onboarding)}
	email := &notificationv1alpha1.Email{}
	err := r.Client.Get(ctx, key, email)
	switch {
	case err == nil:
		mirrorDelivery(onboarding, email)
		return nil
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("reading Email %s: %w", key.Name, err)
	}

	email, found, err := r.completionEmail(ctx, onboarding, key)
	if err != nil || !found {
		return err
	}
	if err := r.Client.Create(ctx, email); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating Email %s: %w", key.Name, err)
	}
	setCondition(onboarding, ConditionOwnerNotified, metav1.ConditionUnknown, ReasonSending,
		fmt.Sprintf("Emailing the Opportunity owner with Email %s.", key.Name))
	log.FromContext(ctx).Info("emailed the Opportunity owner", "email", key.Name)
	return nil
}

// completionEmail builds the Opportunity owner's email. It reports found
// false, with the reason on OwnerNotified, when there is no owner to email.
func (r *ProvisioningReconciler) completionEmail(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, key types.NamespacedName) (*notificationv1alpha1.Email, bool, error) {
	opportunity := &crmv1alpha1.Opportunity{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: onboarding.Spec.OpportunityRef.Name}, opportunity); err != nil {
		if apierrors.IsNotFound(err) {
			setCondition(onboarding, ConditionOwnerNotified, metav1.ConditionFalse, ReasonOwnerNotFound,
				fmt.Sprintf("Opportunity %s no longer exists, so there is no owner to notify.", onboarding.Spec.OpportunityRef.Name))
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading Opportunity %s: %w", onboarding.Spec.OpportunityRef.Name, err)
	}
	owner := &iamv1alpha1.User{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: opportunity.Spec.OwnerRef.Name}, owner); err != nil {
		if apierrors.IsNotFound(err) {
			setCondition(onboarding, ConditionOwnerNotified, metav1.ConditionFalse, ReasonOwnerNotFound,
				fmt.Sprintf("User %s, who owns Opportunity %s, no longer exists.", opportunity.Spec.OwnerRef.Name, opportunity.Name))
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading User %s: %w", opportunity.Spec.OwnerRef.Name, err)
	}
	company := &crmv1alpha1.Company{}
	companyName := onboarding.Spec.CompanyRef.Name
	if err := r.Client.Get(ctx, types.NamespacedName{Name: companyName}, company); err == nil && company.Spec.DisplayName != "" {
		companyName = company.Spec.DisplayName
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, false, fmt.Errorf("reading Company %s: %w", companyName, err)
	}
	submitter, err := r.userName(ctx, onboarding.Status.Submission.SubmittedBy.Name)
	if err != nil {
		return nil, false, err
	}
	// The name the customer submitted, which may correct the one staff
	// prepared.
	organization := onboarding.Status.OrganizationRef.Name
	submission := &crmv1alpha1.OnboardingSubmission{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: onboarding.Status.Submission.SubmissionRef.Name}, submission); err != nil && !apierrors.IsNotFound(err) {
		return nil, false, fmt.Errorf("reading submission %s: %w", onboarding.Status.Submission.SubmissionRef.Name, err)
	}
	if details := submission.Spec.OrganizationDetails; details != nil && details.DisplayName != "" {
		organization = details.DisplayName
	}
	ownerName := owner.Spec.GivenName
	if ownerName == "" {
		ownerName = owner.Spec.Email
	}

	return &notificationv1alpha1.Email{
		ObjectMeta: metav1.ObjectMeta{
			Name:        key.Name,
			Namespace:   key.Namespace,
			Annotations: map[string]string{onboardingAnnotation: onboarding.Name},
		},
		Spec: notificationv1alpha1.EmailSpec{
			TemplateRef: notificationv1alpha1.TemplateReference{Name: r.CompletionEmailTemplate},
			Recipient:   notificationv1alpha1.EmailRecipient{UserRef: notificationv1alpha1.EmailUserReference{Name: owner.Name}},
			Variables: []notificationv1alpha1.EmailVariable{
				{Name: "RecipientName", Value: ownerName},
				{Name: "CompanyName", Value: companyName},
				{Name: "OrganizationDisplayName", Value: organization},
				{Name: "SubmitterName", Value: submitter},
				{Name: "OrganizationURL", Value: r.organizationURL(onboarding.Status.OrganizationRef.Name)},
			},
		},
	}, true, nil
}

// organizationURL is the organization's page in the staff portal.
func (r *ProvisioningReconciler) organizationURL(organization string) string {
	return strings.TrimSuffix(r.StaffPortalURL, "/") + "/customers/organizations/" + organization
}

// userName is a User's full name, or their email, or their name when the
// User no longer exists.
func (r *ProvisioningReconciler) userName(ctx context.Context, name string) (string, error) {
	user := &iamv1alpha1.User{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: name}, user); err != nil {
		if apierrors.IsNotFound(err) {
			return name, nil
		}
		return "", fmt.Errorf("reading User %s: %w", name, err)
	}
	if full := strings.TrimSpace(user.Spec.GivenName + " " + user.Spec.FamilyName); full != "" {
		return full, nil
	}
	return user.Spec.Email, nil
}

// mirrorDelivery copies the Email's Delivered condition onto OwnerNotified.
func mirrorDelivery(onboarding *crmv1alpha1.OrganizationOnboarding, email *notificationv1alpha1.Email) {
	delivered := apimeta.FindStatusCondition(email.Status.Conditions, ConditionDelivered)
	if delivered == nil {
		setCondition(onboarding, ConditionOwnerNotified, metav1.ConditionUnknown, ReasonSending,
			fmt.Sprintf("Emailing the Opportunity owner with Email %s.", email.Name))
		return
	}
	setCondition(onboarding, ConditionOwnerNotified, delivered.Status, delivered.Reason, delivered.Message)
}

func setCondition(onboarding *crmv1alpha1.OrganizationOnboarding, condition string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&onboarding.Status.Conditions, metav1.Condition{
		Type:               condition,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: onboarding.Generation,
	})
}
