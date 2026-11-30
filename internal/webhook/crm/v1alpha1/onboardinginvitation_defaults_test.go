// SPDX-License-Identifier: AGPL-3.0-only

package v1alpha1

import (
	"context"
	"testing"

	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// invitationDefaulter is the defaulter registered for invitations.
func invitationDefaulter(reader client.Reader, s *runtime.Scheme) *ownerDefaulter {
	return &ownerDefaulter{reader: reader, scheme: s,
		newOwner:  func() client.Object { return &crmv1alpha1.OrganizationOnboarding{} },
		ownerName: []string{"spec", "onboardingRef", "name"},
		steps:     []defaultStep{recordInviter, defaultRecipientEmail(reader)}}
}

func createRequestBy(uid, raw string) admission.Request {
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Operation: admissionv1.Create,
		UserInfo:  authenticationv1.UserInfo{Username: "alice@datum.example", UID: uid},
		Object:    runtime.RawExtension{Raw: []byte(raw)},
	}}
}

// patchTo returns the patch operation for path, if any.
func patchTo(patches []jsonpatch.JsonPatchOperation, path string) (jsonpatch.JsonPatchOperation, bool) {
	for _, p := range patches {
		if p.Path == path {
			return p, true
		}
	}
	return jsonpatch.JsonPatchOperation{}, false
}

func TestInvitationDefaulter(t *testing.T) {
	s := runtime.NewScheme()
	if err := crmv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	onboarding := &crmv1alpha1.OrganizationOnboarding{ObjectMeta: metav1.ObjectMeta{Name: "acme-onboarding", UID: types.UID("onboarding-uid")}}
	jane := &crmv1alpha1.Person{ObjectMeta: metav1.ObjectMeta{Name: "jane"}, Spec: crmv1alpha1.PersonSpec{Email: "jane@acme.example"}}
	reader := fake.NewClientBuilder().WithScheme(s).WithObjects(onboarding, jane).Build()
	d := invitationDefaulter(reader, s)
	ctx := context.Background()

	t.Run("records the requester as the inviter and copies the Person's email", func(t *testing.T) {
		resp := d.Handle(ctx, createRequestBy("340583683847097153",
			`{"apiVersion":"crm.miloapis.com/v1alpha1","kind":"OnboardingInvitation","metadata":{"name":"i"},"spec":{"onboardingRef":{"name":"acme-onboarding"},"personRef":{"name":"jane"}}}`))
		if !resp.Allowed {
			t.Fatalf("expected allowed, got %v", resp.Result)
		}
		if op, ok := patchTo(resp.Patches, "/spec/inviterRef"); !ok || op.Value.(map[string]any)["name"] != "340583683847097153" {
			t.Errorf("expected the inviter to be recorded, got %+v", resp.Patches)
		}
		if op, ok := patchTo(resp.Patches, "/spec/recipientEmail"); !ok || op.Value != "jane@acme.example" {
			t.Errorf("expected the Person's email to be copied, got %+v", resp.Patches)
		}
		if _, ok := patchTo(resp.Patches, "/metadata/ownerReferences"); !ok {
			t.Errorf("expected the owner reference, got %+v", resp.Patches)
		}
	})

	t.Run("replaces an inviter the client sent", func(t *testing.T) {
		resp := d.Handle(ctx, createRequestBy("340583683847097153",
			`{"apiVersion":"crm.miloapis.com/v1alpha1","kind":"OnboardingInvitation","metadata":{"name":"i"},"spec":{"onboardingRef":{"name":"acme-onboarding"},"personRef":{"name":"jane"},"recipientEmail":"jane@acme.example","inviterRef":{"name":"someone-else"}}}`))
		op, ok := patchTo(resp.Patches, "/spec/inviterRef/name")
		if !ok || op.Value != "340583683847097153" {
			t.Errorf("expected the client's inviter to be replaced, got %+v", resp.Patches)
		}
	})

	t.Run("removes the inviter when the request has no User", func(t *testing.T) {
		resp := d.Handle(ctx, createRequestBy("",
			`{"apiVersion":"crm.miloapis.com/v1alpha1","kind":"OnboardingInvitation","metadata":{"name":"i"},"spec":{"onboardingRef":{"name":"acme-onboarding"},"personRef":{"name":"jane"},"recipientEmail":"jane@acme.example","inviterRef":{"name":"someone-else"}}}`))
		op, ok := patchTo(resp.Patches, "/spec/inviterRef")
		if !ok || op.Operation != "remove" {
			t.Errorf("expected the client's inviter to be removed, got %+v", resp.Patches)
		}
	})

	t.Run("keeps a recipient email the client sent", func(t *testing.T) {
		resp := d.Handle(ctx, createRequestBy("340583683847097153",
			`{"apiVersion":"crm.miloapis.com/v1alpha1","kind":"OnboardingInvitation","metadata":{"name":"i"},"spec":{"onboardingRef":{"name":"acme-onboarding"},"personRef":{"name":"jane"},"recipientEmail":"other@acme.example"}}`))
		if _, ok := patchTo(resp.Patches, "/spec/recipientEmail"); ok {
			t.Errorf("expected the client's email to be kept for validation to judge, got %+v", resp.Patches)
		}
	})

	t.Run("a missing Person is left to validation", func(t *testing.T) {
		resp := d.Handle(ctx, createRequestBy("340583683847097153",
			`{"apiVersion":"crm.miloapis.com/v1alpha1","kind":"OnboardingInvitation","metadata":{"name":"i"},"spec":{"onboardingRef":{"name":"acme-onboarding"},"personRef":{"name":"nobody"}}}`))
		if !resp.Allowed {
			t.Fatalf("expected allowed, got %v", resp.Result)
		}
		if _, ok := patchTo(resp.Patches, "/spec/recipientEmail"); ok {
			t.Errorf("expected no email, got %+v", resp.Patches)
		}
	})
}

func TestSubmissionDefaulter(t *testing.T) {
	s := runtime.NewScheme()
	if err := crmv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	invitation := &crmv1alpha1.OnboardingInvitation{ObjectMeta: metav1.ObjectMeta{Name: "acme-onboarding-jane", UID: types.UID("invitation-uid")}}
	reader := fake.NewClientBuilder().WithScheme(s).WithObjects(invitation).Build()
	d := &ownerDefaulter{reader: reader, scheme: s,
		newOwner:  func() client.Object { return &crmv1alpha1.OnboardingInvitation{} },
		ownerName: []string{"spec", "invitationRef", "name"}}

	resp := d.Handle(context.Background(), createRequest(
		`{"apiVersion":"crm.miloapis.com/v1alpha1","kind":"OnboardingSubmission","metadata":{"name":"acme-onboarding-jane"},"spec":{"onboardingRef":{"name":"acme-onboarding"},"invitationRef":{"name":"acme-onboarding-jane"}}}`))
	if len(resp.Patches) != 1 || resp.Patches[0].Path != "/metadata/ownerReferences" {
		t.Fatalf("expected one patch to /metadata/ownerReferences, got %+v", resp.Patches)
	}
	ref := resp.Patches[0].Value.([]any)[0].(map[string]any)
	if ref["kind"] != "OnboardingInvitation" || ref["name"] != "acme-onboarding-jane" || ref["uid"] != "invitation-uid" {
		t.Errorf("owner reference is %v, want the invitation", ref)
	}
}
