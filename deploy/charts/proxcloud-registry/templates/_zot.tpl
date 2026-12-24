{{- /*
Zot's whole configuration. A pass of the portal is the only login: signed with its key, issued by "proxcloud" for this
host (Zot takes `service` as the audience). `dedupe` stays off: with it one project's layer is a link to another's.
`keepUntagged` stays out: it would switch on a database beside the images. `commit` writes a finished upload to the disk
before it is answered, or a machine that loses power loses images Docker was told are stored. `gcMaxSchedulerDelay` is
the longest random pause before each repository of a clean-up pass: Zot's own 30 s make a pass over 200 repositories
last about 50 minutes.
*/ -}}
{{- define "registry.zotConfig" -}}
{
  "distSpecVersion": "1.1.1",
  "storage": {
    "rootDirectory": "/var/lib/registry",
    "dedupe": false,
    "commit": true,
    "gc": true,
    "gcDelay": "{{ int64 .Values.cleanup.uploadDelaySeconds }}s",
    "gcInterval": "{{ int64 .Values.cleanup.intervalSeconds }}s",
    "gcMaxSchedulerDelay": "1s",
    "retention": {
      "delay": "{{ int64 .Values.cleanup.untaggedDelaySeconds }}s",
      "policies": [{"repositories": ["**"], "deleteUntagged": true}]
    }
  },
  "http": {
    "address": "127.0.0.1",
    "port": "5000",
    "compat": ["docker2s2"],
    "auth": {
      "bearer": {
        "realm": "https://{{ .Values.host }}/token",
        "service": "{{ .Values.host }}",
        "issuer": "proxcloud",
        "cert": "/etc/registry/pass.pub"
      }
    }
  },
  "log": {"level": "info"}
}
{{- end }}
