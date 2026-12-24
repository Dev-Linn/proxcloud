# Teammates and Invitations

Projects are meant to be shared. Anyone with the right permissions can invite a colleague by email; the colleague follows a link, accepts inside the portal, and is a project member from that moment on. All of this happens under **Organization → Members**.

## Inviting by email

1. Open **Organization → Members**.
2. In the invite area, type the teammate's **email address**.
3. Click **Send invite**. ProxCloud mails them a personal invitation link.

An invitation is valid for 24 hours. Until it is accepted it is listed under **Pending invitations** on the same page, with **Revoke**: a revoked invitation's link stops working, and you can invite the person again. A project owner or admin sees every pending invitation of the project; anyone else sees the ones they sent. Each pending invitation also has **Copy link**: if the email does not arrive, send the link yourself.

### When your site sends no email

Whether mail is set up is the operator's choice. On a site without it the Members page says so, and **Send invite** does not claim to have sent anything: the dialog shows the invitation link with **Copy link**, and the link stays available in **Pending invitations**. Send it to your teammate yourself. They can also do without the link: once they sign in with the invited email address, the invitation is waiting on their start page.

The link alone does not let anyone into the project. Accepting needs an account with the invited email address, and that address must be verified. On a site without mail the sign-in service cannot send a verification mail either: if the invitation does not show up after sign-in, ask your operator to create your account for that address in the operator console. The start page of an account whose address is not confirmed says so.

The address is compared as you typed it, except for upper and lower case of plain letters: `Kate@Example.com` reaches `kate@example.com`, but `k.ate@example.com` or `kate+work@example.com` is another address, and so is any address that only looks the same. Someone signed in with another address who opens the link is told, with the invited address partly hidden (`k***@example.com`), to sign in with that one. **Switch account** signs them out of the sign-in service too, so the next sign-in can be the other account, and brings them back to the invitation.

If the person is already part of your organization, skip the email round-trip: use **Add to project** to attach an existing organization member straight to the current project. Pick the member, assign a role, and click **Add to project**.

## Inviting someone to the organization

To give someone a place in the organization itself, with an organization role, use **Invite to organization** on the Members page: type their email address, pick a role, tick the projects they should join (the project you are in is ticked; none ticked means the organization only), and click **Send invite**. They become a member only when they accept, signed in with that address, which their account must have verified. The invitation is valid for 7 days, and on a site without mail the dialog shows its link to copy, as above. The answer is the same whether or not someone already has an account with the address, and the person is not in the member list until they accept.

Whoever may manage the organization's members also sees **Pending organization invitations** on the Members page: address, role, projects and expiry of each, with **Copy link** and **Revoke**. A revoked invitation's link stops working; you can invite the person again. Revoking follows the rule of removing a member: an invitation to the owner role is revoked by an owner only.

Giving a role other than member needs the right to manage roles, and nobody can give a role with more rights than their own. If the person who sent an invitation loses that right before it is accepted, accepting it fails: ask for a new invitation. The same holds for a project invitation: its sender must still be allowed to invite to the project when it is accepted.

In an organization that requires single sign-on, a project invitation to an address outside the organization's verified domains needs the right to manage the organization's members, not only the project's. A project owner can still invite colleagues at the company's address.

## Accepting an invitation

The invitation email, or the link you copied, is a deep link into the portal (`/join-project?invite-token=…`, or `/join-organization?invite-token=…` for an organization invitation). When the recipient opens it:

1. They sign in with the invited address. The sign-in page offers only ways that prove the address: **Continue with Google** where the site has it, or a password account the operator made. After the sign-in they are back on the invitation.
2. The portal presents the invitation with the project's name and two buttons: **Accept invite** or **Decline**.
3. Accepting makes them a member and drops them straight into the project. Declining throws the invitation away. Accepting joins the project and its organization together: if the project cannot take them (it is suspended), they join neither.

![Current invitation screen with a synthetic project invitation and Accept invite / Decline controls](/docs-img/join-project-accept.png)

## Roles and permissions

Every project member has a role, shown and editable through **Set role** on the Members page:

| Role | Typical rights |
|------|----------------|
| OWNER | Full control: the project, its members, and its resources |
| ADMIN | Manage resources and everyday settings |
| MEMBER | Work with the project's cloud resources |

New invitees arrive as a regular member. That lets them create and manage cloud resources, but **not** rename or delete the project, invite anyone else, or remove members — those stay with owners and admins. If your operator has enabled custom roles, you'll find them under **Organization → Roles**. A role's name starts with a letter and holds letters, digits and underscores only; it is stored in upper case (`BILLING_VIEWER`).

### When something is refused

A message that you do not have permission says what is missing: the permission, the project or organization it is missing on, your own role there, and which roles can give you another one. For example: *It needs project:delete on the project shop. Your role in the organization Example Ltd is MEMBER, which does not hold it. An owner or admin of the organization can give you a role that does.* It does not say who those people are; look up the owners and admins on the Members page. A program reads the same from `errors.details` of the API's answer.

"Your access could not be checked right now" is something else: nothing was refused and your role is as it was. Try again in a moment.

## Removing members

Owners and admins can remove someone from the project whenever needed, via **Remove from project** on the Members page. Removal cuts off project access at once; it does not delete the person's account or touch their membership in other projects.

Every membership change — invites sent, accepted or revoked, members removed, roles changed — is written to **Organization → Audit log**.
