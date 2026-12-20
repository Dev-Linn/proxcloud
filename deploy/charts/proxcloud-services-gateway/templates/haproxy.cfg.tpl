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
  # request means zero; for uploads require an explicit bounded length.
  http-request deny deny_status 400 unless { req.ver -m str 1.1 }
  http-request deny deny_status 400 if { req.fhdr(upgrade) -m found } or { req.fhdr(transfer-encoding) -m found }
  acl has_length req.fhdr_cnt(content-length) -m int eq 1
  http-request deny deny_status 400 if { method PUT POST } !has_length
  http-request deny deny_status 400 if { req.fhdr_cnt(content-length) -m int gt 1 }
  http-request deny deny_status 413 if has_length !{ req.fhdr(content-length) -m reg ^[0-9]{1,10}$ }
  http-request deny deny_status 413 if { req.hdr_val(content-length) gt {{ int $s3.maxBodyBytes }} }

  http-request set-header X-Forwarded-For %[src]
  http-request set-header X-Real-IP %[src]
  http-request set-header Forwarded "for=%[src];proto=https"
  http-request set-header X-Forwarded-Proto https
  http-request del-header X-Forwarded-Host
  use_backend tenant_s3 if tenant_sni tenant_host

backend tenant_s3
  filter bwlim-out downloads default-limit 10m default-period 1s
  http-response set-bandwidth-limit downloads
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
