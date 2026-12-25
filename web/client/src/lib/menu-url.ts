import offered from "@/lib/menu-url-placeholders.json"

// The placeholders the admin API offers: typed by the file, so a name without a value here fails the build.
type MenuUrlPlaceholder = keyof typeof offered
// The scheme, the user part, the host and the port of a URL: after "://" a browser skips further slashes,
// backslashes, tabs and newlines, then reads the host up to the next / ? # or backslash (cut here at / ? #: a
// placeholder after a backslash is not filled either).
export const originRe = /^[^/?#]*:\/\/[\t\n\r/\\]*[^/?#]*/

// Renders an admin-configured Custom Menu item ("More" section). IFRAME
// renderMode embeds the (variable-substituted) URL full-page; other modes get
// a link. Each placeholder the admin API offers (lib/menu-url-placeholders.json) is replaced by its
// URL-encoded value, or by nothing when there is none; any other {{…}} stays as written. The scheme and the host
// stay as written too: a value never chooses the site.
export function substituteUrlVariables(url: string, vars: Record<MenuUrlPlaceholder, string | undefined>): string {
  const origin = url.match(originRe)?.[0] ?? ""
  return (
    origin +
    url
      .slice(origin.length)
      .replace(/\{\{([\w.]+)\}\}/g, (token, name: string) =>
        Object.hasOwn(offered, name) ? encodeURIComponent(vars[name as MenuUrlPlaceholder] ?? "") : token,
      )
  )
}
