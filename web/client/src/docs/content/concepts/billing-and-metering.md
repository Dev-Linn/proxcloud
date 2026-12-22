# How Metering and Billing Work

ProxCloud is a billing platform in front of a cloud: its job is to measure what you use, price it, and turn that into bills against your account. This page explains the model so the numbers on your invoices make sense. For the hands-on side, see [Activating Billing](/docs/getting-started/account-setup) and [Savings Plans](/docs/guides/savings-plans).

## Metering usage

The platform continuously tracks the resources in each project — how long a server ran, how much block and object storage you held, and so on — scoped to the project that owns them. This metered usage is the raw input to billing; it's gathered by the same background jobs that keep your resources in sync with the underlying cloud (see [How Provisioning Works](/docs/concepts/provisioning)).

## From usage to a bill

When your operator runs scheduled billing, the platform turns accumulated usage into a bill:

1. Usage over the period is priced at the operator's rates.
2. Any **savings plan** discount is applied. In a month whose matching usage reaches the plan's committed amount, the committed amount is discounted at the plan's rate; usage above it is billed at the normal price. A month below the commitment gets no discount, and there is no minimum charge. For a contract paid upfront, matching usage up to the commitment is already paid and is taken off the bill. See [Savings Plans](/docs/guides/savings-plans) for the tiers and terms.
3. The resulting bill is charged against your account.

Finished bills and the payments that settled them are kept under **Billing → History**.
For differences between running totals and issued bills, see [Invoice rounding](/docs/concepts/billing-and-metering/invoice-rounding).

## Balance, credits, and how charges are covered

Your account carries a few different pots of value, all visible at the top of **Billing**:

- **Balance** — your account credit and promotional credit minus what your unpaid bills still ask for. A deposit adds to it and bills draw it down, so it can read below zero: see "What a negative balance means" below.
- **Account credit** — what you deposited, and credit the operator has granted you.
- **Promotional credit** — credit from a redeemed promo code (there's a **Promo code** box on the Funds tab) or a sign-up/activation bonus.

A saved card, meanwhile, isn't stored value — it's a way for the platform to charge you directly when that's how your account settles.

## What a negative balance means

The balance shown at the top of **Billing** is your credit minus what your unpaid bills still ask for, the running month's bill included. It reads below zero as soon as your usage runs past your credit. For an account that settles its bills by card and holds no deposit, that is the normal state between two payments, not an overdue debt.

A negative balance does not by itself stop you from creating resources, and what you create keeps being billed. What stops you is a **suspension** of the billing profile, and when that happens is your operator's policy: at a balance they chose, a number of days after an unpaid bill's due date, or never automatically where they have not turned automatic suspension on. An operator can also suspend a profile by hand. The check runs every 30 minutes, so an automatic suspension can follow the limit by that long. Ask your operator which policy applies to you.

A suspension does more than refuse a create. The projects the profile pays for are suspended: their running servers are paused, their running sandboxes are deleted, their functions are stopped, and whatever would add usage is refused until the balance is paid. You can still read, stop and delete resources. A paused server keeps its disks, and your volumes, buckets, snapshots and paused sandboxes stay as they are. Resuming a paused sandbox is currently not offered, with or without a suspension (see [Sandboxes](/docs/guides/sandboxes)), so the end of a suspension does not bring one back either.

Once a payment takes the account back inside the operator's limits, the limit of their first warning included, the profile and its projects resume, and the servers the suspension paused run again. The sandboxes it deleted do not come back: what was in a running sandbox and in no snapshot is lost. A project the operator disabled by hand waits for the operator, and a payment alone may not lift a suspension the operator set by hand.

In an organization, every member with the built-in **Member** role can read the billing profile, its balance, its bills and its payment history, also for projects they are not a member of. That role cannot add funds, manage cards or pay a bill; owners and admins can.

## Why activation gates everything

Because every resource meters into a bill, the platform won't let you create billable resources until it knows who to bill and how you'll pay — that's what [account activation](/docs/getting-started/account-setup) establishes. Some operators activate accounts by manual identity or business validation instead of a deposit or card; either way, the account stays inactive, and resource creation locked, until billing is squared away.
