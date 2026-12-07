// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	iamv1alpha1 "go.miloapis.com/milo/pkg/apis/iam/v1alpha1"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// Provenance labels, annotations, and field manager for resources CRM creates
// in other services. CRM never owns provisioned resources: deleting an
// onboarding must not delete a live organization or billing account, so they
// carry labels and annotations instead of owner references.
const (
	managedByLabel        = "app.kubernetes.io/managed-by"
	managedByValue        = "crm.miloapis.com"
	onboardingUIDLabel    = "crm.miloapis.com/organization-onboarding-uid"
	displayNameAnnotation = "kubernetes.io/display-name"

	// Annotations on resources CRM creates for an onboarding (such as Emails
	// or provisioned organizations) so watches can map them back. Annotations
	// are used instead of labels because CRM names can exceed 63 characters.
	onboardingAnnotation = "crm.miloapis.com/onboarding"
	invitationAnnotation = "crm.miloapis.com/invitation"

	provisioningFieldManager = "crm-operator-provisioning"
)

// BindingName is the name of the PolicyBinding that gives an invitation's
// redeemer access to its submission: one per invitation, named after its UID.
func BindingName(invitation *crmv1alpha1.OnboardingInvitation) string {
	return "crm-onboarding-" + string(invitation.UID)
}

// EmailName is the name of the Email that sends an invitation: one per
// invitation, named after its UID, so it is sent at most once.
func EmailName(invitation *crmv1alpha1.OnboardingInvitation) string {
	return "crm-invitation-" + string(invitation.UID)
}

// CompletionEmailName is the Email that tells the Opportunity owner an
// onboarding completed: one per onboarding, named after its UID, so it is
// sent at most once.
func CompletionEmailName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "crm-onboarding-completed-" + string(onboarding.UID)
}

// OrganizationName is the organization an onboarding provisions: named after
// the onboarding's UID, so a retry or restart finds the one it created. Milo
// requires organization names to start with "org-" and be at most 50
// characters; a UID is 36.
func OrganizationName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "org-" + string(onboarding.UID)
}

// BillingAccountName is the billing account an onboarding provisions, in its
// organization's namespace.
func BillingAccountName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "onboarding-" + string(onboarding.UID)
}

// BillingArrangementName is the Invoice BillingArrangement an onboarding
// provisions for its billing account. One stable name means a retry never
// creates a second, overlapping arrangement.
func BillingArrangementName(onboarding *crmv1alpha1.OrganizationOnboarding) string {
	return "onboarding-" + string(onboarding.UID)
}

// MembershipName is the OrganizationMembership that makes a User an
// organization's member, following Milo's own naming, in the organization's
// namespace.
func MembershipName(user string) string {
	return "member-" + user
}

// provenance returns the labels and annotations every provisioned resource
// carries.
func provenance(onboarding *crmv1alpha1.OrganizationOnboarding) (labels, annotations map[string]string) {
	return map[string]string{
		managedByLabel:     managedByValue,
		onboardingUIDLabel: string(onboarding.UID),
	}, map[string]string{
		onboardingAnnotation: onboarding.Name,
	}
}

// provisionedBy reports whether obj was provisioned by onboarding.
func provisionedBy(obj metav1.Object, onboarding *crmv1alpha1.OrganizationOnboarding) bool {
	return obj.GetLabels()[onboardingUIDLabel] == string(onboarding.UID)
}

// emailKey normalises an email address for index lookups and comparisons.
// Milo doesn't normalise User.spec.email, so both sides are lower-cased.
func emailKey(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// formatUserDisplayName returns a User's full name, or their email if no name
// is set.
func formatUserDisplayName(user *iamv1alpha1.User) string {
	if full := strings.TrimSpace(user.Spec.GivenName + " " + user.Spec.FamilyName); full != "" {
		return full
	}
	return user.Spec.Email
}

func ptrTime(t time.Time) *metav1.Time {
	mt := metav1.NewTime(t)
	return &mt
}
