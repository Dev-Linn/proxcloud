# Account Activation

A new sign-up can't consume cloud resources until its billing profile is activated. This page covers what activation actually does, how to let ProxCloud activate accounts on its own, and how to approve or reject customers by hand.

## What an account is made of

Three objects together form a customer account:

| Object | Role |
|---|---|
| User | The person who logs in — the identity-provider subject, email, and name. |
| Project | The workspace where cloud resources (servers, volumes, networks, and so on) live. |
| Billing profile | The financial entity — it holds the balance, bills, and transactions, and links one or more users and projects. |

Activation is a state change on the **billing profile**: it moves to `ACTIVE`. At that point ProxCloud provisions the account. It bootstraps each project onto the enabled Proxmox provider(s): it creates the project's resource pool and a default security group; the provider's default quota applies to the project until it gets its own. Then it issues any configured sign-up credits. Access to the project is governed by ProxCloud's own project membership and roles; no per-user account is created on the cluster. Until then the customer can sign in but has no usable cloud project.

## Creating a user yourself

Customers normally register on their own. **Client area → Users → Create user** makes the account for them: you get a temporary password, shown once, to pass on, and the user sets their own at first login. **Delete user** also removes the login and takes the user out of every organization and project. It refuses the only owner of an organization and names it ([how to get past it](/docs/reference/users)). A refusal changes nothing, except when the user became an organization's only owner while the delete ran: then the login is already gone; give the organization another owner and send the delete again. Create user needs the bundled Keycloak with SSO enabled, which the installer sets up; with another identity provider it refuses and users appear here at their first login.

## Letting ProxCloud activate automatically

Open **System → Billing configuration** and switch to the **Activation** tab. The settings here say what a customer must do, besides filling in the billing details, for ProxCloud to activate them with no admin in the loop. With every constraint `DISABLED`, which is the default, saving the billing details for the first time activates the profile.

![Current Activation tab with synthetic auto-activation constraints and promotional credit example](/docs-img/billing-configuration-activation.png)

*Illustration captured from the current admin UI with synthetic local mock data; it is not evidence of live activation or provisioning.*

Turn on **Auto-activation enabled** to let a card or a deposit activate a customer. With the switch off, a card or a deposit never meets the **Payment method** constraint. The switch changes nothing else: with every constraint `DISABLED`, the billing details still activate a customer while it is off. To activate every customer by hand, leave the switch off and set **Payment method** to `REQUIRED`.

Each condition is a constraint set to one of three modes:

| Mode | Effect |
|---|---|
| `REQUIRED` | Must be met; activation is blocked until it is. |
| `ALTERNATIVE` | Satisfying any one alternative clears the group, as long as every `REQUIRED` constraint is also met. |
| `DISABLED` | Ignored completely. |

The constraints on offer:

| Constraint | What the customer has to do |
|---|---|
| Payment method | Save a card or make a deposit. The next two rows say which one. With **Payment method** `DISABLED` they have no effect; with both of them `DISABLED`, a card or a deposit will do. |
| Payment method — card | Save a card on file (needs a card-capable gateway such as Stripe). A card counts until the month before the one it expires in. |
| Payment method — deposit | Pay in at least the **Minimum deposit amount** set on the same tab, in the base currency and without tax. Several deposits add up. Refunded deposits and credits granted by an admin do not count. Leave the minimum empty to accept any deposit. |
| Billing profile validation | Have an admin approve the profile in the validation queue (below). |

ProxCloud has no KYC integration, so there is no KYC constraint on the tab.

Filling in the billing details is always part of the flow: ProxCloud never activates a profile on its own while its billing form is empty. The constraints are checked when the customer saves the billing details for the first time, saves a card or makes a deposit, and when an admin approves a validation. Changing them does not activate customers who already wait: activate those by hand.

A profile that the customer's own details, card or deposit activated gets its sign-up credits at once. Its projects are set up on the provider when a member opens them.

## The validation queue

If **Billing profile validation** is `REQUIRED` or `ALTERNATIVE`, a new customer who saves the billing details and is not activated by that arrives in **Client area → Validations** as a `PENDING` entry. An entry can stay in the queue after the customer is active: when you activated the profile by hand, or when both constraints are `ALTERNATIVE` and a card or a deposit was enough. Approving or rejecting it then changes nothing on the profile.

![Current validation queue with a synthetic pending customer and Approve and Reject controls](/docs-img/validations-queue.png)

*Local mock illustration only; no customer decision was submitted.*

For each entry, review the customer's submitted details, then:

- **Approve** — the validation flips to `APPROVED`. The billing profile is activated (kicking off the provisioning described above) and the customer is emailed, unless the profile still waits for a payment method: **Payment method** is `REQUIRED`, or it is `ALTERNATIVE` while the validation is `REQUIRED`, and it is not met yet. The profile is then activated by the card or the deposit, or by hand, and the customer gets no email about it.
- **Reject** — the validation flips to `REJECTED`. The customer gets no email: tell them what to correct. When they save their billing details again, a new entry arrives.

## Activating by hand

You can activate a `NEW` profile directly at any time, whatever the constraints say. Open it under **Client area → Billing profiles** and use the **Activate** action. Suspend and resume live in the same place.

