// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// OnboardingSubmissionSpec is what the customer completes, and nothing else.
// CRM seeds it from the onboarding when it creates the submission. The
// customer then corrects it and submits.
//
// Once submitted, nothing in the spec can change.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.submitted) || !oldSelf.submitted || self == oldSelf",message="the submission was submitted; it can't be changed"
type OnboardingSubmissionSpec struct {
	// OnboardingRef is the onboarding this submission completes. It can't be
	// changed.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="onboardingRef can't be changed"
	OnboardingRef OrganizationOnboardingReference `json:"onboardingRef"`

	// InvitationRef is the invitation this submission belongs to. It can't be
	// changed. The submission has the invitation's name, and the invitation
	// owns it.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="invitationRef can't be changed"
	InvitationRef OnboardingInvitationReference `json:"invitationRef"`

	// OrganizationDetails are the details of the organization to create.
	//
	// +optional
	OrganizationDetails *OnboardingOrganizationDetails `json:"organizationDetails,omitempty"`

	// Billing is the customer's billing contact, tax registrations, and
	// invoice details. Invoice details are only accepted when the payment
	// arrangement in status.terms is Invoice.
	//
	// +optional
	Billing *OnboardingBillingDetails `json:"billing,omitempty"`

	// Submitted, when true, is the customer's acceptance of the submission:
	// their details, and the terms in status. It asks CRM to set up the
	// organization, locks the whole spec in the same write, and can't be set
	// back to false.
	//
	// +optional
	Submitted bool `json:"submitted,omitempty"`
}

// OnboardingSubmissionTerms are the terms staff agreed with the customer,
// copied from the onboarding when CRM creates the submission.
type OnboardingSubmissionTerms struct {
	// CompanyRef is the Company the organization is for. CRM links the new
	// organization to it.
	//
	// +kubebuilder:validation:Required
	CompanyRef CompanyReference `json:"companyRef"`

	// Billing is the currency, payment arrangement, and agreement reference.
	//
	// +kubebuilder:validation:Required
	Billing OnboardingBillingTerms `json:"billing"`

	// InvoiceAuthorization is the staff User who authorized Invoice billing,
	// and when.
	//
	// +optional
	InvoiceAuthorization *InvoiceAuthorization `json:"invoiceAuthorization,omitempty"`
}

// OnboardingSubmissionStatus is what CRM recorded about the submission. Only
// CRM writes it; the customer can read it but not change it.
type OnboardingSubmissionStatus struct {
	// Terms are the terms the customer accepts by submitting, copied from the
	// onboarding, which is locked by then. With the spec, they are everything
	// CRM needs to set up the organization.
	//
	// +optional
	Terms *OnboardingSubmissionTerms `json:"terms,omitempty"`

	// Conditions report problems with the submission, such as missing
	// required details.
	//
	// TODO(#14): the agreement versions to accept, and the condition types.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the spec generation the status reflects.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// OnboardingSubmission is what one recipient accepts to complete an
// OrganizationOnboarding: the details they complete in spec, and the terms
// staff agreed in status. Together they are everything CRM needs to set up the
// organization. CRM creates one for each invitation when it sends it; the
// customer reads and updates only their own, through a binding on that one
// record, and never the onboarding. Staff can read submissions but not change
// them. When its invitation ends, by expiry, revocation, supersession, or
// cancellation, CRM deletes the submission, and with it the customer's
// binding; a new invitation gets a new submission, seeded from the
// onboarding again. The invitation stays as the record.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:selectablefield:JSONPath=`.spec.onboardingRef.name`
// +kubebuilder:selectablefield:JSONPath=`.spec.invitationRef.name`
// +kubebuilder:printcolumn:name="Onboarding",type=string,JSONPath=`.spec.onboardingRef.name`
// +kubebuilder:printcolumn:name="Invitation",type=string,JSONPath=`.spec.invitationRef.name`
// +kubebuilder:printcolumn:name="Payment",type=string,JSONPath=`.status.terms.billing.paymentArrangement`
// +kubebuilder:printcolumn:name="Submitted",type=boolean,JSONPath=`.spec.submitted`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type OnboardingSubmission struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OnboardingSubmissionSpec   `json:"spec"`
	Status OnboardingSubmissionStatus `json:"status,omitempty"`
}

// OnboardingSubmissionList contains a list of OnboardingSubmissions.
//
// +kubebuilder:object:root=true
type OnboardingSubmissionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OnboardingSubmission `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &OnboardingSubmission{}, &OnboardingSubmissionList{})
		metav1.AddToGroupVersion(scheme, GroupVersion)
		return nil
	})
}
