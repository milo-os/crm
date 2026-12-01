#!/bin/sh
# Stands in for redemption, which is #14: verifies the User's email, records
# them on the invitation's status as CRM will, and creates the customer's
# PolicyBinding the way CRM will, named after the invitation's UID.
#
# Usage: redeem.sh <invitation> <user>
set -eu

invitation="$1"
user="$2"

kubectl patch user "$user" --subresource=status --type=merge \
  -p '{"status":{"emailVerification":"Verified"}}'

kubectl patch onboardinginvitation "$invitation" --subresource=status --type=merge \
  -p "{\"status\":{\"phase\":\"Redeemed\",\"redeemedTime\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\",\"redeemedUserRef\":{\"name\":\"$user\"}}}"

uid=$(kubectl get onboardinginvitation "$invitation" -o jsonpath='{.metadata.uid}')
onboarding=$(kubectl get onboardinginvitation "$invitation" -o jsonpath='{.spec.onboardingRef.name}')
submission_uid=$(kubectl get onboardingsubmission "$invitation" -o jsonpath='{.metadata.uid}')
user_uid=$(kubectl get user "$user" -o jsonpath='{.metadata.uid}')

kubectl create -f - <<EOF
apiVersion: iam.miloapis.com/v1alpha1
kind: PolicyBinding
metadata:
  name: crm-onboarding-$uid
  namespace: milo-system
  labels:
    crm.miloapis.com/onboarding: $onboarding
    crm.miloapis.com/invitation: $invitation
spec:
  roleRef:
    name: crm.miloapis.com-onboarding-customer
    namespace: milo-system
  subjects:
    - kind: User
      name: $user
      uid: $user_uid
  resourceSelector:
    resourceRef:
      apiGroup: crm.miloapis.com
      kind: OnboardingSubmission
      name: $invitation
      uid: $submission_uid
EOF
