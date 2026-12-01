// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// InvitationPhase is where an OnboardingInvitation is in its lifecycle.
//
// +kubebuilder:validation:Enum=Pending;Sent;Redeemed;Expired;Revoked
type InvitationPhase string

const (
	// InvitationPhasePending is an invitation staff created that CRM hasn't
	// sent yet.
	InvitationPhasePending InvitationPhase = "Pending"
	// InvitationPhaseSent is an invitation delivered to the recipient and not
	// yet redeemed.
	InvitationPhaseSent InvitationPhase = "Sent"
	// InvitationPhaseRedeemed is an invitation whose recipient started the
	// onboarding; CRM recorded them in redeemedUserRef. It no longer expires,
	// and they can work on the onboarding while it is the current invitation.
	InvitationPhaseRedeemed InvitationPhase = "Redeemed"
	// InvitationPhaseExpired is an invitation whose link expired before it
	// was redeemed. The onboarding keeps its progress.
	InvitationPhaseExpired InvitationPhase = "Expired"
	// InvitationPhaseRevoked is an invitation that no longer works because
	// staff revoked it, a newer invitation superseded it, or its onboarding
	// was cancelled. The Revoked condition says which.
	InvitationPhaseRevoked InvitationPhase = "Revoked"
)

// OnboardingInvitationSpec is who the invitation is for. Staff send an
// onboarding by creating an invitation; resending or replacing the recipient
// is creating another one, which supersedes the rest. Nothing but revoked can
// change afterwards. Everything CRM does with the invitation is in status.
//
// The onboarding and Person must exist, and the Person must work for the
// onboarding's Company.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.inviterRef) || (has(self.inviterRef) && self.inviterRef == oldSelf.inviterRef)",message="inviterRef can't be changed or removed once set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.revoked) || !oldSelf.revoked || (has(self.revoked) && self.revoked)",message="a revoked invitation can't be restored; send a new one"
type OnboardingInvitationSpec struct {
	// OnboardingRef is the onboarding the invitation is for. It can't be
	// changed. Resending or replacing an invitation continues the same
	// onboarding. The onboarding owns the invitation: deleting the onboarding
	// deletes the invitation.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="onboardingRef can't be changed"
	OnboardingRef OrganizationOnboardingReference `json:"onboardingRef"`

	// PersonRef is the Person invited. It can't be changed; to invite someone
	// else, the onboarding's invitation is replaced.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="personRef can't be changed"
	PersonRef PersonReference `json:"personRef"`

	// RecipientEmail is the Person's email when the invitation was sent. When
	// staff leave it empty, CRM's defaulting webhook copies it from the
	// Person; either way it must be the Person's email. It can't be changed,
	// so changing the Person later never redirects an invitation already
	// sent. Only a User whose verified email matches it can redeem the
	// invitation.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:XValidation:rule="self.matches('^[^@[:space:]]+@[^@[:space:]]+[.][^@[:space:]]+$')",message="must be an email address, such as jane@example.com"
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="recipientEmail can't be changed"
	RecipientEmail string `json:"recipientEmail,omitempty"`

	// InviterRef is the staff User who sent the invitation. CRM's defaulting
	// webhook records it from the authenticated request when the invitation is
	// created, replacing anything the client sent, so it can't be forged. The
	// User must exist. It can't be changed or removed.
	//
	// +optional
	InviterRef *UserReference `json:"inviterRef,omitempty"`

	// Revoked, when true, asks CRM to revoke the invitation: its recipient
	// loses access, and the onboarding keeps its progress for a later
	// invitation. It can't be set back to false. CRM records the result in
	// status.phase.
	//
	// +optional
	Revoked bool `json:"revoked,omitempty"`
}

// OnboardingInvitationStatus is what CRM has recorded about the invitation.
// Only CRM writes it; staff roles can read it but not change it, so clients
// can't claim a redemption.
//
// The invitation holds no link, credential, or anything else that grants
// access to the onboarding. Access comes from IAM, which CRM grants to the
// recipient.
//
// TODO(#14): record agreement acceptance here or on the onboarding: which
// agreement version, the redeeming User, and when. It belongs to this
// recipient, so a replacement starts without it.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.redeemedUserRef) || (has(self.redeemedUserRef) && self.redeemedUserRef == oldSelf.redeemedUserRef)",message="redeemedUserRef can't be changed or removed once set"
type OnboardingInvitationStatus struct {
	// Phase is where the invitation is in its lifecycle. The conditions give
	// the details, such as why it was revoked. CRM's invitation controller
	// sets it as it sends, expires, and revokes the invitation, and as the
	// recipient redeems it (#14).
	//
	// +optional
	Phase InvitationPhase `json:"phase,omitempty"`

	// SentTime is when CRM sent the invitation.
	//
	// +optional
	SentTime *metav1.Time `json:"sentTime,omitempty"`

	// ExpiresAt is when the invitation stops working if it hasn't been
	// redeemed: seven days after it was sent, by default. A redeemed
	// invitation doesn't expire, and an expired one doesn't erase the
	// onboarding's progress. To re-invite, staff create a new invitation.
	//
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`

	// RedeemedUserRef is the Milo User who redeemed the invitation: the
	// signed-in User whose verified email matched recipientEmail. While this
	// is the onboarding's current invitation, only this User can work on the
	// onboarding, and on completion this User becomes the organization's
	// first administrator. The User must exist, have recipientEmail as their
	// email, and have verified it. Once set, it can't be changed or removed.
	//
	// TODO(#12, #14): set by CRM when the recipient starts the onboarding.
	//
	// +optional
	RedeemedUserRef *UserReference `json:"redeemedUserRef,omitempty"`

	// RedeemedTime is when the invitation was redeemed.
	//
	// TODO(#12, #14): set by CRM when the recipient starts the onboarding.
	//
	// +optional
	RedeemedTime *metav1.Time `json:"redeemedTime,omitempty"`

	// Conditions report delivery, redemption, expiration, and revocation, for
	// example when the invitation is replaced or the onboarding is cancelled.
	//
	// TODO(#13, #14): define the condition types once the actions are built.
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

// OnboardingInvitation is one recipient's invitation to complete an
// OrganizationOnboarding. Staff create it to send, resend, or replace; they
// can revoke it but not change anything else. It is cluster-scoped and visible
// only to Milo staff.
//
// An onboarding can have many invitations over time, one per send or
// replacement. The newest live one is current (status.currentInvitationRef);
// CRM revokes the older ones. List an
// onboarding's or a Person's invitations with a field selector on
// spec.onboardingRef.name or spec.personRef.name.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:selectablefield:JSONPath=`.spec.onboardingRef.name`
// +kubebuilder:selectablefield:JSONPath=`.spec.personRef.name`
// +kubebuilder:printcolumn:name="Onboarding",type=string,JSONPath=`.spec.onboardingRef.name`
// +kubebuilder:printcolumn:name="Person",type=string,JSONPath=`.spec.personRef.name`
// +kubebuilder:printcolumn:name="Recipient",type=string,JSONPath=`.spec.recipientEmail`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Inviter",type=string,JSONPath=`.spec.inviterRef.name`,priority=1
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.status.expiresAt`
// +kubebuilder:printcolumn:name="Redeemed By",type=string,JSONPath=`.status.redeemedUserRef.name`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type OnboardingInvitation struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OnboardingInvitationSpec   `json:"spec"`
	Status OnboardingInvitationStatus `json:"status,omitempty"`
}

// OnboardingInvitationList contains a list of OnboardingInvitations.
//
// +kubebuilder:object:root=true
type OnboardingInvitationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OnboardingInvitation `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(GroupVersion, &OnboardingInvitation{}, &OnboardingInvitationList{})
		metav1.AddToGroupVersion(scheme, GroupVersion)
		return nil
	})
}
