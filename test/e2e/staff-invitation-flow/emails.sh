#!/bin/sh
# Lists the names of the Emails CRM sent for an onboarding or an invitation.
# CRM records both in annotations, which kubectl can't select by, so this
# filters with JSONPath.
#
# Usage: emails.sh onboarding|invitation <name>
set -eu

kubectl get emails -n milo-system -o jsonpath="{range .items[?(@.metadata.annotations.crm\.miloapis\.com/$1==\"$2\")]}{.metadata.name}{\"\\n\"}{end}"
