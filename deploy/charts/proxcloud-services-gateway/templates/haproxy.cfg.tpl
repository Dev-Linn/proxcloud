{{- define "servicesGateway.config" -}}
{{- $s3 := .Values.s3 -}}
{{- $adminSrc := join " " $s3.adminSources -}}
global
  log stdout format raw local0
  maxconn 1024
  ssl-load-extra-files key

defaults
  mode http
  log global
  timeout http-request 10s
  timeout http-keep-alive 10s
  timeout connect 5s
  timeout client 60s
  timeout server 60s
  timeout queue 5s
  retries 0
  # Without this a client may switch to HTTP/2 by its preface, whatever ALPN offers.
  option disable-h2-upgrade
  # The gateway's refusals are S3 errors: clients print the Code and Message. HAProxy's own parser
  # answers a malformed message in HTML before any rule or http-error applies.
  {{- range list
    (list 400 "InvalidRequest" "The gateway refused the framing of this request, or its body did not arrive in time. Use HTTP/1.1 with one Content-Length, or, for a PUT, Transfer-Encoding: chunked with a STREAMING payload and one x-amz-decoded-content-length.")
    (list 403 "AccessDenied" "The gateway does not serve this host, method or path.")
    (list 413 "EntityTooLarge" (printf "One request holds at most %d bytes. Use a multipart upload with smaller parts." (int $s3.maxBodyBytes)))
    (list 429 "SlowDown" "Too many requests from this address. Reduce the request rate.")
    (list 502 "ServiceUnavailable" "The object store gave no valid answer. Try again.")
    (list 503 "ServiceUnavailable" "The object store is not available. Try again.")
    (list 504 "ServiceUnavailable" "The object store did not answer in time. Try again.") }}
  http-error status {{ index . 0 }} content-type application/xml string '<?xml version="1.0" encoding="UTF-8"?><Error><Code>{{ index . 1 }}</Code><Message>{{ index . 2 }}</Message></Error>'
  {{- end }}

frontend tenant_https
  bind 0.0.0.0:8443 ssl crt /etc/gateway/tls/server.pem ssl-min-ver TLSv1.2 strict-sni alpn http/1.1
  # Only log fields assigned after validation. Never log the URI, headers or query.
  log-format '{"host":"%[var(txn.host)]","bucket":"%[var(txn.bucket)]","method":"%[var(txn.method)]","status":%ST,"bytes_sent":%B}'
  stick-table type ip size 100k expire 30s store http_req_rate(1s)
  http-request track-sc0 src
  http-request deny deny_status 429 if { sc_http_req_rate(0) gt {{ int $s3.requestsPerSecond }} }

  acl tenant_sni ssl_fc_sni -m str -i {{ $s3.hostname }}
  acl tenant_host req.fhdr(host) -m str -i {{ $s3.hostname }} {{ $s3.hostname }}:443
  http-request deny unless tenant_sni tenant_host { req.fhdr_cnt(host) -m int eq 1 }
  http-request set-var(txn.host) str({{ $s3.hostname }})
  http-request deny unless { method GET HEAD PUT POST DELETE OPTIONS }
  http-request set-var(txn.method) method

  # Origin form only. Keep the original signed request target, including escapes,
  # query order and repeated slashes inside keys. Reject ambiguous paths, never clean them.
  acl service_root path -m str /
  acl bucket_path path_reg ^/[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/|$)
  acl reserved path_reg -i ^/(rustfs|minio|admin|console|api|ui|browser|static|assets|index[.]html|favicon[.]ico)(/|$)
  acl reserved path_reg -i ^/(metrics|prometheus|health|healthz|livez|readyz|debug|login|oauth|sts|swagger|openapi[.]json)(/|$)
  acl ambiguous path_reg -i '(^|/)([.]|%2e){1,2}(/|$)' '%(00|25|2f|5c)' '[\\#]'
  http-request deny unless { url_beg / }
  http-request deny unless service_root or bucket_path
  http-request deny if service_root !{ method GET HEAD }
  http-request deny if reserved or ambiguous
  http-request set-var(txn.bucket) path,word(1,/) if bucket_path

  # No tunnels or unbounded framing. A missing length on a bodyless HTTP/1
  # request means zero; an upload states its size, in one of two ways: one
  # Content-Length, or, as current AWS SDKs send by default, chunked with a
  # STREAMING-* payload and one x-amz-decoded-content-length. HAProxy cannot
  # count a chunked body: it checks the declared size, and RustFS refuses a
  # STREAMING-* body of any other size (tests/test_runtime.py). With both a
  # Content-Length and chunked, HAProxy drops the length before these rules,
  # sends the store chunked alone and closes the connection after the answer.
  http-request deny deny_status 400 unless { req.ver -m str 1.1 }
  http-request deny deny_status 400 if { req.fhdr(upgrade) -m found }
  acl chunked req.fhdr(transfer-encoding) -m found
  acl has_length req.fhdr_cnt(content-length) -m int eq 1
  http-request deny deny_status 400 if { method PUT POST } !has_length !chunked
  http-request deny deny_status 400 if { req.fhdr_cnt(content-length) -m int gt 1 }
  http-request deny deny_status 413 if has_length !{ req.fhdr(content-length) -m reg ^[0-9]{1,10}$ }
  http-request deny deny_status 413 if { req.hdr_val(content-length) gt {{ int $s3.maxBodyBytes }} }
  http-request deny deny_status 400 unless !chunked or { method PUT } { req.fhdr(x-amz-content-sha256) -m beg STREAMING- } { req.fhdr_cnt(x-amz-decoded-content-length) -m int eq 1 }
  http-request deny deny_status 413 if chunked !{ req.fhdr(x-amz-decoded-content-length) -m reg ^[0-9]{1,10}$ }
  http-request deny deny_status 413 if chunked { req.hdr_val(x-amz-decoded-content-length) gt {{ int $s3.maxBodyBytes }} }

  http-request set-header X-Forwarded-For %[src]
  http-request set-header X-Real-IP %[src]
  http-request set-header Forwarded "for=%[src];proto=https"
  http-request set-header X-Forwarded-Proto https
  http-request del-header X-Forwarded-Host
  # A client that waits for "100 Continue" never sends the body of a refused upload, and HAProxy would
  # read the next request on the connection as that body. So a refused upload ends its connection.
  http-after-response set-header Connection close if { method PUT POST } { status ge 400 }
  use_backend tenant_s3 if tenant_sni tenant_host

backend tenant_s3
  filter bwlim-out downloads default-limit 10m default-period 1s
  http-response set-bandwidth-limit downloads
  # After a refusal the store and HAProxy still read and drop what the client goes on sending: not at full speed.
  filter bwlim-in refused default-limit 10m default-period 1s
  http-response set-bandwidth-limit refused if { status ge 400 }
  server objectstore objectstore-svc.{{ $s3.tenantNamespace }}.svc.cluster.local:9000 check

# Admin ports (9443 tenant store, 9444 internal store): the portal's admin API over the same
# certificate and SNI host, admitted only from the configured admin sources and never otherwise.
frontend tenant_admin_https
  bind 0.0.0.0:8444 ssl crt /etc/gateway/tls/server.pem ssl-min-ver TLSv1.2 strict-sni alpn http/1.1
  log-format '{"host":"%[var(txn.host)]","port":"tenant-admin","method":"%[var(txn.method)]","status":%ST,"bytes_sent":%B}'
  acl tenant_sni ssl_fc_sni -m str -i {{ $s3.hostname }}
  acl tenant_host req.fhdr(host) -m str -i {{ $s3.hostname }}:9443
  acl admin_src src {{ $adminSrc }}
  http-request deny unless admin_src
  http-request deny unless tenant_sni tenant_host { req.fhdr_cnt(host) -m int eq 1 }
  http-request deny deny_status 400 unless { req.ver -m str 1.1 }
  http-request deny deny_status 400 if { req.fhdr(upgrade) -m found } or { req.fhdr(transfer-encoding) -m found }
  http-request deny deny_status 400 if { req.fhdr_cnt(content-length) -m int gt 1 }
  http-request deny unless { method GET HEAD PUT POST DELETE OPTIONS }
  http-request set-var(txn.host) str({{ $s3.hostname }})
  http-request set-var(txn.method) method
  http-request set-header X-Forwarded-For %[src]
  http-request set-header X-Real-IP %[src]
  http-request set-header Forwarded "for=%[src];proto=https"
  http-request set-header X-Forwarded-Proto https
  http-request del-header X-Forwarded-Host
  use_backend tenant_admin if tenant_sni tenant_host

backend tenant_admin
  server objectstore objectstore-svc.{{ $s3.tenantNamespace }}.svc.cluster.local:9000 check

frontend internal_admin_https
  bind 0.0.0.0:8445 ssl crt /etc/gateway/tls/server.pem ssl-min-ver TLSv1.2 strict-sni alpn http/1.1
  log-format '{"host":"%[var(txn.host)]","port":"internal-admin","method":"%[var(txn.method)]","status":%ST,"bytes_sent":%B}'
  acl tenant_sni ssl_fc_sni -m str -i {{ $s3.hostname }}
  acl tenant_host req.fhdr(host) -m str -i {{ $s3.hostname }}:9444
  acl admin_src src {{ $adminSrc }}
  http-request deny unless admin_src
  http-request deny unless tenant_sni tenant_host { req.fhdr_cnt(host) -m int eq 1 }
  http-request deny deny_status 400 unless { req.ver -m str 1.1 }
  http-request deny deny_status 400 if { req.fhdr(upgrade) -m found } or { req.fhdr(transfer-encoding) -m found }
  http-request deny deny_status 400 if { req.fhdr_cnt(content-length) -m int gt 1 }
  http-request deny unless { method GET HEAD PUT POST DELETE OPTIONS }
  http-request set-var(txn.host) str({{ $s3.hostname }})
  http-request set-var(txn.method) method
  http-request set-header X-Forwarded-For %[src]
  http-request set-header X-Real-IP %[src]
  http-request set-header Forwarded "for=%[src];proto=https"
  http-request set-header X-Forwarded-Proto https
  http-request del-header X-Forwarded-Host
  use_backend internal_admin if tenant_sni tenant_host

backend internal_admin
  server objectstore-internal objectstore-internal-svc.{{ $s3.internalNamespace }}.svc.cluster.local:9000 check
{{- end -}}
