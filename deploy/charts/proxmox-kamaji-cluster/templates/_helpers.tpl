{{- /* "true" when controlPlane.kind is kubeadm (the platform's own cluster), "" for kamaji (a tenant cluster). */ -}}
{{- define "pkc.kubeadm" -}}
{{- $kind := (.Values.controlPlane | default dict).kind | default "kamaji" -}}
{{- if not (has $kind (list "kamaji" "kubeadm")) -}}
{{- fail (printf "controlPlane.kind %q: kamaji or kubeadm" $kind) -}}
{{- end -}}
{{- if eq $kind "kubeadm" }}true{{ end -}}
{{- end -}}
{{- /* "true" when the cluster gets its autoscaler (autoscaler.yaml): a group autoscales, or autoscaler.enabled. */ -}}
{{- define "pkc.autoscaler" -}}
{{- $on := (.Values.autoscaler | default dict).enabled -}}
{{- range .Values.nodeGroups }}{{- if .autoscale }}{{- $on = true }}{{- end }}{{- end -}}
{{- if $on }}true{{ end -}}
{{- end -}}
{{- /*
The shares of one count over the PVE nodes of a group, as JSON {<node>: <machines>}: the placement map when there is
one, else an even split, the first nodes taking the remainder. Input: group, key (the map's value name), countKey (the
count's), count, nodes, atLeast (the map may place more than count; without it exactly count).
*/ -}}
{{- define "pkc.shares" -}}
{{- $in := . -}}
{{- $placement := index $in.group $in.key | default dict -}}
{{- $sum := 0 -}}
{{- range $node, $n := $placement -}}
{{- if not (has $node $in.nodes) -}}
{{- fail (printf "node group %s: %s names node %q, which machineImageId has no image on" $in.group.name $in.key $node) -}}
{{- end -}}
{{- if lt (int $n) 0 -}}
{{- fail (printf "node group %s: %s of node %q is negative" $in.group.name $in.key $node) -}}
{{- end -}}
{{- $sum = add $sum (int $n) -}}
{{- end -}}
{{- if and $placement (or (lt (int $sum) $in.count) (and (gt (int $sum) $in.count) (not $in.atLeast))) -}}
{{- fail (printf "node group %s: %s places %d machines, %s is %d" $in.group.name $in.key (int $sum) $in.countKey $in.count) -}}
{{- end -}}
{{- $shares := dict -}}
{{- $n := len $in.nodes -}}
{{- range $i, $node := $in.nodes -}}
{{- $share := div $in.count $n -}}
{{- if lt $i (int (mod $in.count $n)) }}{{- $share = add1 $share }}{{- end -}}
{{- if $placement }}{{- $share = int (get $placement $node | default 0) }}{{- end -}}
{{- $_ := set $shares $node (int $share) -}}
{{- end -}}
{{- toJson $shares -}}
{{- end -}}
