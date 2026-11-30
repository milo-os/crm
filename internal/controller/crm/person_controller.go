// SPDX-License-Identifier: AGPL-3.0-only

package crm

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	crmv1alpha1 "go.miloapis.com/crm/api/crm/v1alpha1"
)

// PersonInvitationsFinalizer makes deleting a Person delete their
// invitations first.
const PersonInvitationsFinalizer = "crm.miloapis.com/invitations"

// personRefField is the selectable field that lists a Person's invitations.
const personRefField = "spec.personRef.name"

// PersonReconciler deletes a deleted Person's invitations. An invitation is
// owned by its onboarding, not its Person, because the garbage collector only
// deletes a record once all its owners are gone; so CRM deletes them itself,
// with a finalizer on the Person. Deleting an invitation deletes its
// submission and the customer's binding with it.
type PersonReconciler struct {
	Client client.Client
	// APIReader lists invitations from the API server, not the cache, so an
	// invitation created a moment ago is never missed.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=people/finalizers,verbs=update
// +kubebuilder:rbac:groups=crm.miloapis.com,resources=onboardinginvitations,verbs=list;delete

// Reconcile returns an error only when a retry can fix it; see "Reconcile
// errors" in CLAUDE.md.
func (r *PersonReconciler) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	person := &crmv1alpha1.Person{}
	if err := r.Client.Get(ctx, req.NamespacedName, person); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if person.DeletionTimestamp.IsZero() {
		if controllerutil.AddFinalizer(person, PersonInvitationsFinalizer) {
			if err := r.Client.Update(ctx, person); err != nil {
				return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(person, PersonInvitationsFinalizer) {
		return ctrl.Result{}, nil
	}
	if err := r.deleteInvitations(ctx, person); err != nil {
		return ctrl.Result{}, err
	}
	controllerutil.RemoveFinalizer(person, PersonInvitationsFinalizer)
	if err := r.Client.Update(ctx, person); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// deleteInvitations deletes every invitation of the Person.
func (r *PersonReconciler) deleteInvitations(ctx context.Context, person *crmv1alpha1.Person) error {
	list := &crmv1alpha1.OnboardingInvitationList{}
	if err := r.APIReader.List(ctx, list, client.MatchingFields{personRefField: person.Name}); err != nil {
		return fmt.Errorf("listing invitations of %s: %w", person.Name, err)
	}
	for i := range list.Items {
		invitation := &list.Items[i]
		if err := r.Client.Delete(ctx, invitation); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting invitation %s: %w", invitation.Name, err)
		}
		log.FromContext(ctx).Info("deleted a deleted Person's invitation", "invitation", invitation.Name)
	}
	return nil
}

// SetupWithManager registers the controller.
func (r *PersonReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("person").
		For(&crmv1alpha1.Person{}).
		Complete(r)
}
