// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

// CompanyReference names a Company. CRM resources are cluster-scoped, so
// the name alone identifies it.
type CompanyReference struct {
	// Name is the Company's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid Company name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// PersonReference names a Person. CRM resources are cluster-scoped, so the
// name alone identifies it.
type PersonReference struct {
	// Name is the Person's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid Person name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// OrganizationReference names a Milo organization
// (resourcemanager.miloapis.com Organization).
type OrganizationReference struct {
	// Name is the organization's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="must be a valid organization name: lowercase letters, digits, and '-', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// UserReference names a Milo User (iam.miloapis.com User).
type UserReference struct {
	// Name is the User's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid User name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// OpportunityReference names an Opportunity. CRM resources are
// cluster-scoped, so the name alone identifies it.
type OpportunityReference struct {
	// Name is the Opportunity's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid Opportunity name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// OnboardingInvitationReference names an OnboardingInvitation. CRM resources
// are cluster-scoped, so the name alone identifies it.
type OnboardingInvitationReference struct {
	// Name is the OnboardingInvitation's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid OnboardingInvitation name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// OnboardingSubmissionReference names an OnboardingSubmission. CRM resources
// are cluster-scoped, so the name alone identifies it.
type OnboardingSubmissionReference struct {
	// Name is the OnboardingSubmission's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid OnboardingSubmission name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// BillingAccountReference names a BillingAccount (billing.miloapis.com). A
// BillingAccount lives in its organization's namespace, so it is found
// together with an organization reference.
type BillingAccountReference struct {
	// Name is the BillingAccount's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid BillingAccount name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}

// OrganizationOnboardingReference names an OrganizationOnboarding. CRM
// resources are cluster-scoped, so the name alone identifies it.
type OrganizationOnboardingReference struct {
	// Name is the OrganizationOnboarding's name.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="must be a valid OrganizationOnboarding name: lowercase letters, digits, '-', and '.', starting and ending with a letter or digit"
	Name string `json:"name"`
}
