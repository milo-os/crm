// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"
	notificationv1alpha1 "go.miloapis.com/milo/pkg/apis/notification/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// readyToComplete reports whether everything the customer needs is ready:
// the organization, its administrator, the billing account, payment, the
// submitter's platform access, and, for Invoice, the billing arrangement.
func (p *provisioning) readyToComplete() bool {
	required := []string{
		crmv1alpha1.ConditionOrganizationReady,
		crmv1alpha1.ConditionAdministratorReady,
		crmv1alpha1.ConditionBillingAccountReady,
		crmv1alpha1.ConditionPaymentReady,
		crmv1alpha1.ConditionPlatformAccessReady,
	}
	if p.invoice() {
		required = append(required, crmv1alpha1.ConditionBillingArrangementReady)
	}

	for _, condition := range required {
		if !apimeta.IsStatusConditionTrue(p.onboarding.Status.Conditions, condition) {
			return false
		}
	}
	return true
}

// completeOnboarding removes the customer's access to their submission, which
// they no longer need, and moves the onboarding to Complete. The binding goes
// first, so a Complete onboarding never leaves one behind.
func (r *OnboardingReconciler) completeOnboarding(ctx context.Context, p *provisioning) error {
	name := p.submission.Spec.InvitationRef.Name

	invitation := &crmv1alpha1.OnboardingInvitation{}
	switch err := r.Client.Get(ctx, types.NamespacedName{Name: name}, invitation); {
	case apierrors.IsNotFound(err):
		// Without the invitation there is no binding left to delete.
	case err != nil:
		return fmt.Errorf("reading invitation %s: %w", name, err)
	default:
		if err := r.deleteBinding(ctx, invitation); err != nil {
			return err
		}
	}

	p.onboarding.Status.Phase = crmv1alpha1.OnboardingPhaseComplete
	p.onboarding.Status.CompletionTime = &metav1.Time{Time: r.clock()}
	log.FromContext(ctx).Info("onboarding complete", "organization", p.onboarding.Status.OrganizationRef.Name)
	return nil
}

// reconcileComplete tells the Opportunity owner the onboarding completed, and
// reports the email's delivery on OwnerNotified. The Email is named after the
// onboarding's UID, so it is sent once. A failed email never reverses
// completion.
func (r *OnboardingReconciler) reconcileComplete(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) error {
	if onboarding.Status.Submission == nil {
		return nil
	}
	if apimeta.IsStatusConditionTrue(onboarding.Status.Conditions, crmv1alpha1.ConditionOwnerNotified) {
		return nil
	}

	key := types.NamespacedName{Namespace: r.EmailNamespace, Name: CompletionEmailName(onboarding)}
	email := &notificationv1alpha1.Email{}
	switch err := r.Client.Get(ctx, key, email); {
	case err == nil:
		mirrorCompletionEmailDelivery(onboarding, email)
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

	setOnboardingCondition(onboarding, crmv1alpha1.ConditionOwnerNotified, metav1.ConditionUnknown, crmv1alpha1.ReasonSending,
		fmt.Sprintf("Emailing the Opportunity owner with Email %s.", key.Name))
	log.FromContext(ctx).Info("emailed the Opportunity owner", "email", key.Name)
	return nil
}

// completionEmail builds the Email to the Opportunity owner. found is false,
// with OwnerNotified saying why, when the Opportunity or its owner is gone.
func (r *OnboardingReconciler) completionEmail(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding, key types.NamespacedName) (email *notificationv1alpha1.Email, found bool, err error) {
	opportunity := &crmv1alpha1.Opportunity{}
	switch err := r.Client.Get(ctx, types.NamespacedName{Name: onboarding.Spec.OpportunityRef.Name}, opportunity); {
	case apierrors.IsNotFound(err):
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionOwnerNotified, metav1.ConditionFalse, crmv1alpha1.ReasonOwnerNotFound,
			fmt.Sprintf("Opportunity %s no longer exists, so there is no owner to notify.", onboarding.Spec.OpportunityRef.Name))
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("reading Opportunity %s: %w", onboarding.Spec.OpportunityRef.Name, err)
	}

	owner := &iamv1alpha1.User{}
	switch err := r.Client.Get(ctx, types.NamespacedName{Name: opportunity.Spec.OwnerRef.Name}, owner); {
	case apierrors.IsNotFound(err):
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionOwnerNotified, metav1.ConditionFalse, crmv1alpha1.ReasonOwnerNotFound,
			fmt.Sprintf("User %s, who owns Opportunity %s, no longer exists.", opportunity.Spec.OwnerRef.Name, opportunity.Name))
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("reading User %s: %w", opportunity.Spec.OwnerRef.Name, err)
	}

	company, err := r.companyDisplayName(ctx, onboarding.Spec.CompanyRef.Name)
	if err != nil {
		return nil, false, err
	}
	submitter, err := r.userDisplayName(ctx, onboarding.Status.Submission.SubmittedBy.Name)
	if err != nil {
		return nil, false, err
	}
	organization, err := r.submittedOrganizationName(ctx, onboarding)
	if err != nil {
		return nil, false, err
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
				{Name: "CompanyName", Value: company},
				{Name: "OrganizationDisplayName", Value: organization},
				{Name: "SubmitterName", Value: submitter},
				{Name: "OrganizationURL", Value: r.organizationURL(onboarding.Status.OrganizationRef.Name)},
			},
		},
	}, true, nil
}

// companyDisplayName is the Company's display name, or its name if it has
// none or is gone.
func (r *OnboardingReconciler) companyDisplayName(ctx context.Context, name string) (string, error) {
	company := &crmv1alpha1.Company{}
	switch err := r.Client.Get(ctx, types.NamespacedName{Name: name}, company); {
	case apierrors.IsNotFound(err):
		return name, nil
	case err != nil:
		return "", fmt.Errorf("reading Company %s: %w", name, err)
	case company.Spec.DisplayName == "":
		return name, nil
	}
	return company.Spec.DisplayName, nil
}

// userDisplayName is the User's full name or email, or their name if they
// are gone.
func (r *OnboardingReconciler) userDisplayName(ctx context.Context, name string) (string, error) {
	user := &iamv1alpha1.User{}
	switch err := r.Client.Get(ctx, types.NamespacedName{Name: name}, user); {
	case apierrors.IsNotFound(err):
		return name, nil
	case err != nil:
		return "", fmt.Errorf("reading User %s: %w", name, err)
	}
	return formatUserDisplayName(user), nil
}

// submittedOrganizationName is the organization name the customer submitted,
// or the organization's name if they gave none.
func (r *OnboardingReconciler) submittedOrganizationName(ctx context.Context, onboarding *crmv1alpha1.OrganizationOnboarding) (string, error) {
	name := onboarding.Status.Submission.SubmissionRef.Name
	submission := &crmv1alpha1.OnboardingSubmission{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: name}, submission); err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("reading submission %s: %w", name, err)
	}
	if details := submission.Spec.OrganizationDetails; details != nil && details.DisplayName != "" {
		return details.DisplayName, nil
	}
	return onboarding.Status.OrganizationRef.Name, nil
}

// organizationURL is the organization's page in the staff portal.
func (r *OnboardingReconciler) organizationURL(organization string) string {
	return strings.TrimSuffix(r.StaffPortalURL, "/") + "/customers/organizations/" + organization
}

// mirrorCompletionEmailDelivery reports the completion Email's Delivered
// condition on OwnerNotified.
func mirrorCompletionEmailDelivery(onboarding *crmv1alpha1.OrganizationOnboarding, email *notificationv1alpha1.Email) {
	delivered := apimeta.FindStatusCondition(email.Status.Conditions, crmv1alpha1.ConditionDelivered)
	if delivered == nil {
		setOnboardingCondition(onboarding, crmv1alpha1.ConditionOwnerNotified, metav1.ConditionUnknown, crmv1alpha1.ReasonSending,
			fmt.Sprintf("Emailing the Opportunity owner with Email %s.", email.Name))
		return
	}
	setOnboardingCondition(onboarding, crmv1alpha1.ConditionOwnerNotified, delivered.Status, delivered.Reason, delivered.Message)
}
