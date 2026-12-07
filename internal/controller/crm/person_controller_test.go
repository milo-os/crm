// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

func personReconciler(t *testing.T, objs ...client.Object) (*PersonReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).
		WithIndex(&crmv1alpha1.OnboardingInvitation{}, personRefField, func(obj client.Object) []string {
			return []string{obj.(*crmv1alpha1.OnboardingInvitation).Spec.PersonRef.Name}
		}).
		Build()
	r := &PersonReconciler{Client: c, APIReader: c, AccessNamespace: accessNamespace}
	if err := r.registerFinalizers(); err != nil {
		t.Fatal(err)
	}
	return r, c
}

func reconcilePerson(t *testing.T, r *PersonReconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func TestPersonGetsTheFinalizer(t *testing.T) {
	jane := &crmv1alpha1.Person{ObjectMeta: metav1.ObjectMeta{Name: "jane"}}
	r, c := personReconciler(t, jane)

	reconcilePerson(t, r, "jane")

	got := &crmv1alpha1.Person{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: "jane"}, got); err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(got, crmv1alpha1.PersonInvitationsFinalizer) {
		t.Errorf("finalizers = %v, want %s", got.Finalizers, crmv1alpha1.PersonInvitationsFinalizer)
	}
}

func TestDeletingAPersonDeletesTheirInvitations(t *testing.T) {
	deleted := metav1.NewTime(now)
	jane := &crmv1alpha1.Person{ObjectMeta: metav1.ObjectMeta{
		Name: "jane", DeletionTimestamp: &deleted, Finalizers: []string{crmv1alpha1.PersonInvitationsFinalizer},
	}}
	janes := invitation("acme-onboarding-jane", "acme-onboarding", crmv1alpha1.InvitationPhaseRedeemed, time.Hour)
	bobs := invitation("acme-onboarding-bob", "acme-onboarding", crmv1alpha1.InvitationPhaseSent, time.Minute)
	bobs.Spec.PersonRef = crmv1alpha1.PersonReference{Name: "bob"}
	r, c := personReconciler(t, jane, janes, bobs, binding(janes))

	reconcilePerson(t, r, "jane")

	assertBindingGone(t, c, janes)

	if err := c.Get(context.Background(), types.NamespacedName{Name: janes.Name}, &crmv1alpha1.OnboardingInvitation{}); !apierrors.IsNotFound(err) {
		t.Errorf("expected Jane's invitation to be deleted, got %v", err)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: bobs.Name}, &crmv1alpha1.OnboardingInvitation{}); err != nil {
		t.Errorf("Bob's invitation should be kept: %v", err)
	}
	// With its finalizer removed, the fake API server finishes deleting Jane.
	if err := c.Get(context.Background(), types.NamespacedName{Name: "jane"}, &crmv1alpha1.Person{}); !apierrors.IsNotFound(err) {
		t.Errorf("expected Jane to be deleted once her invitations were, got %v", err)
	}
}
