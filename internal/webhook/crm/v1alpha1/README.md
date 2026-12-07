# CRM admission rules at a glance

Every rule that guards the `crm.miloapis.com` resources, in one place: what is
checked, what can change, when, and by whom. Keep it in step with the code when
a rule changes.

## Who enforces what

| Layer | Its job | Where |
|---|---|---|
| IAM | Who may write a resource at all | `config/components/iam/` (staff roles, and the customer role); CRM binds the customer to their own submission when they redeem an invitation (#14) |
| Schema (CEL) | Field shapes, and what can never or no longer change | `+kubebuilder:validation:XValidation` markers in `api/crm/v1alpha1/` |
| Validating webhooks | References exist and agree with each other | rules in `internal/validation/crm/`, wired by this package |
| Defaulting webhook | Each new record is owned by the record it belongs to; an invitation records its inviter and defaults its recipient email | `owners.go`, `onboardinginvitation_webhook.go` |

The webhooks never decide who may write; that is IAM's job. The one place
they look at the requester is to record an invitation's inviter, and to
confirm that what was recorded is the requester. They fail closed
(`failurePolicy=fail`): if a referenced record can't be read, the request is
refused.

**Who writes:**

- **Staff** write the spec of Companies, People, Opportunities, and
  onboardings; they create invitations (sending) and revoke them. They read
  submissions but can't change them, and can't delete onboardings or
  invitations. Staff roles can read status but not change it.
- **The customer** writes only their own OnboardingSubmission, once they
  redeem their invitation (#14).
- **CRM** writes status, creates submissions, and deletes a deleted Person's
  invitations.

## Reference rules

A reference is checked when it is **set or changed**, never again afterwards.
Deleting a record later never blocks unrelated edits to the records that name
it.

| Rule | Checked |
|---|---|
| Every reference points to a record that exists: CRM records, Milo Organizations and Users, Billing's BillingAccounts | when set or changed |
| People on an Opportunity work for the Opportunity's Company | when a Person is added |
| An onboarding's Opportunity is with the onboarding's Company | on create |
| An invitation's Person works for the onboarding's Company | on create |
| An invitation's Person has the `crm.miloapis.com/invitations` finalizer CRM's Person controller adds, and isn't being deleted, so the invitation can't outlive them | on create |
| An invitation's onboarding isn't cancelled, submitted, or complete: those can't be sent again | on create |
| An invitation's `recipientEmail` is its Person's email (ignoring case); the defaulter copies it when it's left out | on create |
| An invitation's `inviterRef` is the requesting User, who exists; a request without a User records none | on create |
| A submission is named after its invitation, and the invitation is for the submission's onboarding | on create |
| A submission has invoice details only when its onboarding's payment arrangement is Invoice | on create, and when they change |
| An onboarding's `currentInvitationRef` is an invitation for that onboarding | when set or changed |
| An onboarding's `organizationRef` is linked in its Company's `organizationRefs`, so it can't record another customer's Organization | when set |
| An onboarding's `billingAccountRef` is in its organization's namespace (`organization-<name>`), so `organizationRef` must be set | when either changes |
| An invitation's `redeemedUserRef` is a User whose email is `recipientEmail` and who has verified it | when set |

Most cross references only need checking on create, because the references
they compare can never change (see below).

## What can change, and when

**Checked by** means: **CEL** is the schema; **webhook** is
`internal/validation/crm`.

### Company

| Field | Can change? | Checked by |
|---|---|---|
| `displayName`, `website` | Yes | CEL: not blank; an http(s) URL |
| `organizationRefs` | Yes, add or remove; CRM adds the organization an onboarding provisions | webhook: each newly linked Organization exists |

### Person

| Field | Can change? | Checked by |
|---|---|---|
| `givenName`, `familyName`, `email` | Yes | CEL: not blank; an email address |
| `companyRef` | **Never**: someone who moves is a new Person | CEL: immutable; webhook: the Company exists (create) |
| `status.userRef` | CRM sets it once | CEL: can't change or be removed once set; webhook: the User exists |

### Opportunity

| Field | Can change? | Checked by |
|---|---|---|
| `displayName`, `description`, `stage` | Yes | CEL |
| `companyRef` | **Never**: a sale to another Company is a new Opportunity | CEL: immutable; webhook: the Company exists (create) |
| `ownerRef` | Yes | webhook: the User exists, when it changes |
| `personRefs` | Yes, add or remove | webhook: each added Person exists and works for the Opportunity's Company |

### OrganizationOnboarding

The spec gets stricter as the onboarding progresses. The phase is the one
recorded before the request:

| Field | Draft | Sent: `Invited`, `InProgress` | Submitted or ended: `Completing`, `Complete`, `Cancelled` |
|---|---|---|---|
| `companyRef`, `opportunityRef` | Never | Never | Never |
| `organizationDetails`, `billing` | Yes | **No**: the customer corrects them in their submission | No |
| `cancelled` | Yes | Yes, until the customer submits | No |

These locks are CEL rules on the OrganizationOnboarding. Once `cancelled` is
`true` it can't go back. The CEL lock starts at `Completing`; between the
customer submitting and CRM moving the onboarding to `Completing`, the
webhook refuses `cancelled: true` when the current invitation's submission is
submitted. A cancel and a submit can still both pass admission at the same
moment; then CRM finds the submission submitted and completes the onboarding
instead, because a submitted onboarding can't be cancelled. Either way,
cancelling never deletes what the customer submitted. On
create, the webhook checks that the Company and Opportunity exist and that
the Opportunity is with that Company.

Status is written only by CRM:

| Field | Can change? | Checked by |
|---|---|---|
| `currentInvitationRef` | Yes: resend and replace move it | webhook: exists, and is an invitation for this onboarding |
| `organizationRef` | Set once | CEL: can't change or be removed; webhook: the Organization exists and the onboarding's Company links it (CRM links it there first) |
| `billingAccountRef` | Set once | CEL: can't change or be removed; webhook: exists in the organization's namespace |
| `invoiceAuthorization.userRef` | CRM records the first send's inviter when the arrangement is Invoice | webhook: the User exists |
| `submission` (which submission, who submitted it, and when) | CRM records it once, when it takes the customer's submission as final | CEL: can't change or be removed; webhook: the submission exists and is for this onboarding, and the submitter is a User who exists |
| `completionTime` | CRM sets it once, when it moves the onboarding to Complete | CEL: can't change or be removed, and only set on a Complete onboarding |

### OnboardingInvitation

Staff create invitations to send, resend, or replace; the newest live one is
current and CRM revokes the rest.

| Field | Can change? | Checked by |
|---|---|---|
| `onboardingRef`, `personRef`, `recipientEmail` | **Never** | CEL: immutable; webhook on create: both exist, the Person works for the onboarding's Company, and `recipientEmail` is the Person's email |
| `inviterRef` | **Never**; the defaulter records it from the request | CEL: can't change or be removed; webhook on create: it is the requesting User, who exists |
| `revoked` | Once, to `true`, until the customer submits | CEL: can't go back to `false`; webhook: not once the invitation's submission is submitted or the onboarding is `Completing` or `Complete` |
| `status.redeemedUserRef` | CRM sets it once | CEL: can't change or be removed; webhook: the User exists, has `recipientEmail` as their email, and has verified it |

### OnboardingSubmission

CRM creates one per invitation, named after it and seeded from the onboarding,
and deletes it when the invitation ends: everything needed to set up the
organization, and what the customer accepts. The spec is what the customer
completes; the terms staff agreed are in status, which only CRM writes. Only
the customer it belongs to writes the spec; staff read it.

| Field | Can change? | Checked by |
|---|---|---|
| `onboardingRef`, `invitationRef` | **Never** | CEL: immutable; webhook on create: the invitation exists and is for the onboarding, and the submission has its name |
| `organizationDetails`, `billing.contactInfo`, `billing.taxIds`, `billing.invoice` | Until submitted | CEL, including email addresses in the form Billing accepts (letters, digits, and `. _ % + -` before the `@`); webhook: invoice details only when the onboarding's payment arrangement is Invoice |
| `submitted` | Once, to `true`; it locks the whole spec in the same write | CEL |
| `status.terms`: the Company, billing currency, payment arrangement, agreement reference, and invoice authorization | CRM copies them from the onboarding when it creates the submission | IAM: the customer can't write status |

Every change to the spec, which is the customer's, is refused unless the
submission's invitation is `Redeemed` and is still the onboarding's current
invitation. Submitting is refused until the organization's `displayName` and
the billing contact's `name` and `email` are set, and while either address has
no `country`: Milo and Billing refuse an address without one.

## Ownership and deletion

CRM's records form one ownership tree, so Milo's garbage collector deletes
everything about a Company with it. Staff can't delete onboardings or
invitations, so cancelled records are kept. CRM deletes the submission of an
invitation that ends (expired, revoked, superseded, or cancelled):

```
Company
├── Person
├── Opportunity
└── OrganizationOnboarding
    └── OnboardingInvitation
        └── OnboardingSubmission
```

- **Setting the owner:** the defaulting webhook adds the owner reference on
  create (`owners.go`). It patches only `metadata.ownerReferences`.
- **Protecting it:** the validating webhooks reject any other owner on
  create, and any change to the owner references afterwards. This applies to
  everyone, so an orphaning delete (`--cascade=orphan`) of a Company or
  onboarding never finishes.
- **One owner per record:** the garbage collector only deletes a record once
  all its owners are gone. That is why an invitation is owned by its
  onboarding, not its Person; deleting a Person deletes their invitations
  through CRM's Person controller, with a finalizer on the Person.
- **Never CRM-owned:** the Organizations, BillingAccounts, and
  BillingArrangements CRM provisions. They carry the onboarding's UID in the
  `crm.miloapis.com/organization-onboarding-uid` label instead of an owner
  reference, and CRM never deletes them. Deleting a CRM record never deletes
  them.
