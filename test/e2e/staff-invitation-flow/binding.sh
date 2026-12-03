#!/bin/sh
# Checks the customer's PolicyBinding for an invitation, every field: it is
# named after the invitation's UID, in milo-system; binds the customer role in
# milo-system; to exactly one subject, the redeemer's User, by name and UID;
# on exactly one resource, the invitation's submission, by name and UID.
#
# Usage: binding.sh <invitation> <user>
set -eu

invitation="$1"
user="$2"
namespace=milo-system
role=crm.miloapis.com-onboarding-customer

invitation_uid=$(kubectl get onboardinginvitation "$invitation" -o jsonpath='{.metadata.uid}')
user_uid=$(kubectl get user "$user" -o jsonpath='{.metadata.uid}')
submission_uid=$(kubectl get onboardingsubmission "$invitation" -o jsonpath='{.metadata.uid}')
name="crm-onboarding-$invitation_uid"

failed=0
check() {
  if [ "$2" != "$3" ]; then
    echo "binding $name: $1 is '$2', want '$3'" >&2
    failed=1
  fi
}

get() {
  kubectl get policybinding "$name" -n "$namespace" -o jsonpath="$1"
}

check "namespace" "$(get '{.metadata.namespace}')" "$namespace"
check "roleRef" "$(get '{.spec.roleRef.name}/{.spec.roleRef.namespace}')" "$role/$namespace"
check "subjects" "$(get '{range .spec.subjects[*]}{.kind}/{.name}/{.uid};{end}')" "User/$user/$user_uid;"
check "resourceRef" \
  "$(get '{.spec.resourceSelector.resourceRef.apiGroup}/{.spec.resourceSelector.resourceRef.kind}/{.spec.resourceSelector.resourceRef.name}/{.spec.resourceSelector.resourceRef.uid}')" \
  "crm.miloapis.com/OnboardingSubmission/$invitation/$submission_uid"
check "resourceKind" "$(get '{.spec.resourceSelector.resourceKind}')" ""
check "labels" "$(get '{.metadata.labels}')" ""
check "annotations" "$(get '{.metadata.annotations}')" ""

exit "$failed"
