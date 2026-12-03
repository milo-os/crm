# [New template]: Organization Onboarding Completed

## Template name

Organization Onboarding Completed

## When is this email sent?

Sent to the Datum salesperson who owns the deal once the customer they invited finishes setting up their organization. Their organization and billing are ready, and the customer is its admin. Sent once per onboarding.

## Which existing email is this most similar to in look and feel?

User Invitation

## Subject line

{OrganizationDisplayName} is all set up on Datum!

## What should the email say?

Greeting: Hi {RecipientName},

Body: Good news! {SubmitterName} from {CompanyName} just finished setting up {OrganizationDisplayName} on Datum. Their organization and billing are ready to go, and {SubmitterName} is the admin.

Here's what you might want to do next:

1. Reach out and welcome them aboard
2. Check in on how they're getting started

Button label: View {OrganizationDisplayName}, linking to {OrganizationURL}, the customer's organization in the staff portal.

## What information does this email need to fill in?

RecipientName, CompanyName, OrganizationDisplayName, SubmitterName, OrganizationURL

## Anything else? (legal copy, urgency, related tickets)

- It goes to Datum staff, not the customer.
- Keep the tone like the Organization Onboarding Invitation email: friendly, short, with numbered next steps.
- Example values: RecipientName `Monica`, CompanyName `Bachmanity`, OrganizationDisplayName `Bachmanity`, SubmitterName `Erlich Bachman`, OrganizationURL `https://staff.datum.net/customers/organizations/org-kd8tf`.
- OrganizationURL is the full link; CRM builds it from the staff portal of each environment (production `staff.datum.net`, staging `staff.staging.env.datum.net`).
- Related: milo-os/crm#16.
