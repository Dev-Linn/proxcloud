# Custom Menu Items

You can add your own links to the client portal navigation — a support desk, a status page, external monitoring, documentation, whatever fits. Custom menu items land in a dedicated section of the client portal sidebar and open the URL you point them at.

## Where to set them up

Go to **System > Custom menu** in the admin portal and choose **Create menu item**.

## The fields

| Field | Description | Example |
|---|---|---|
| Display name | The label shown in the client sidebar. | `Support` |
| URL | The link target, usually an external tool. It may carry URL placeholders (below). The portal opens an item only when its URL starts with `http://` or `https://`, as written here and once its placeholders are filled; it shows any other item as not configured. | `https://support.example.com` |
| Icon | An icon name / CSS-class string stored with the item. | `support` |
| Order | The item's place in the client sidebar's custom section: lower numbers come first. The arrows in the list change it too. | `1` |
| Render mode | **Iframe (embedded)**, the default, shows the URL in a frame inside the client portal. Many sites refuse to be framed, which leaves an empty frame: choose **Open in new window** for those, and the portal shows a button that opens the URL in a new tab. | **Open in new window** |

The icon value is saved with the menu item, but the client sidebar currently renders every custom menu item with a generic external-link icon and does not use the stored value, so this field has no visible effect for now.

## URL placeholders

The client portal replaces these in the URL with the values of the person who opens the item and of the project they are in:

- `{{project.id}}`, `{{project.name}}`
- `{{user.id}}`, `{{user.email}}`, `{{user.firstName}}`, `{{user.lastName}}`
- `{{billingProfile.id}}`, `{{billingProfile.name}}`, `{{billingProfile.email}}` (the billing profile the project bills to; its name is the contact's full name, else the company name, else the email, else the id)

For example, `https://support.example.com/new?email={{user.email}}&project={{project.id}}` opens as `https://support.example.com/new?email=jane%40example.com&project=prj-1234`.

- Placeholders are filled in the path, the query and the fragment of the URL, each value URL-encoded. A placeholder in the scheme, the user part, the host name or the port is not filled: it stays in the URL as written, so a value never decides which site the item opens.
- A placeholder without a value (a person with no last name, for example) is replaced by nothing. Any other `{{…}}` text stays in the URL as written.
- The values are sent to the configured site as part of the URL, and that site may keep them in its logs. Put in a link only the placeholders that site should receive.

The **Custom menu** page lists the same placeholders under **URL variables you can use**.

## How it behaves

- Hit **Save** and the item goes live immediately — clients see it on their next page load, with no redeploy.
- Items are listed together in the custom section of the client portal navigation.
- A display name that is also the name of a service (`Registry`, `DNS`, `Kubernetes`, `Database`, `Network`, `Object store` and so on, in any letter case) never opens the console page of that service. Where your site offers that service, the console page takes the name and **your link is not shown**: give the link another name, such as `Company registry`, before you switch the service on.

