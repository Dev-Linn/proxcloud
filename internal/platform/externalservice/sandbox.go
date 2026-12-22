package externalservice

// sandbox.go — typed accessors for the "sandbox" provider kind (config.provider == "sandbox"):
// customer sandboxes as gVisor pods on a dedicated Kubernetes cluster. Document shape:
//
//	{
//	  "name": "Sandboxes AZ1", "type": "CLOUD", "status": "PRIVATE",
//	  "config": {
//	    "provider": "sandbox",
//	    "region":   "az1",
//	    "regions":  {"az1": {}},
//	    "services": {"sandbox": {"az1": true}},
//	    "sandbox": {
//	      "runtimeClass": "gvisor",                    // default
//	      "templates": {                               // the ONLY images offered
//	        "python":  {"image": "python:3.12-slim", "cpu": 1, "memoryGiB": 2, "description": "Python 3.12"},
//	        "pytorch": {"image": "pytorch/pytorch:2.9.1-cuda12.8-cudnn9-runtime", "cpu": 4, "memoryGiB": 16,
//	                    "gpu": {"model": "nvidia-3090", "count": 1}}  // optional default GPU
//	      },
//	      "gpuModels": ["nvidia-3090"],                // node label node-restriction.kubernetes.io/proxcloud-gpu values
//	      "envd":      true,                           // run E2B's envd (E2B-compatible API)
//	      "domain":    "sbx.example.org",              // E2B_DOMAIN served by sandbox-proxy
//	      "templateRegistry": "registry.example.org/t",  // custom templates + snapshots (t/<project>/<template>)
//	      "registryPrune":    "on",                      // "dry-run" logs, "" off (secret.registryGcUser/Password)
//	      "buildStorage": {"endpoint": "http://s3.internal:9000", "bucket": "pc-sandbox-builds", "region": "us-east-1",
//	                       "podEndpoint": ""},           // contexts of template builds (secret.buildStorageAccessKey/SecretKey)
//	      "functions": {"enabled": false, "minInstances": 0, "maxMinInstances": 0, "idleSeconds": 300,
//	                    "minIdleSeconds": 60, "maxIdleSeconds": 3600, "maxCpuMillis": 2000, "maxMemoryMi": 4096,
//	                    "maxFunctions": 20, "maxInstances": 5,
//	                    "projectQuota": {"functions": 20, "vcpus": 8, "ramMb": 16384},  // serverless functions (off by default)
//	                    "public": {"enabled": false, "allowedProjects": ["<project id>"],   // public endpoints (off by default)
//	                               "rateLimit": {"rps": 20, "burst": 40}}},
//	      "limits": {"maxCpu": 8, "maxMemoryGiB": 32, "maxGpus": 1, "maxTimeoutSeconds": 86400,
//	                 "defaultTimeoutSeconds": 3600, "maxConcurrent": 10, "maxConcurrentGpus": 1}
//	    }
//	  },
//	  "secret": {"kubeconfig": "<proxcloud SA kubeconfig of the sandbox cluster>",
//	             "proxyWakeToken": "<the bearer sandbox-proxy sends to the wake endpoint (stage 56 generates it)>",
//	             "functionWakeToken": "<the bearer sandbox-proxy sends to the function wake and activity routes>",
//	             "functionPublicWakeToken": "<the public sandbox-proxy's bearer on the same routes, public functions only>"}
//	}
//
// Like dbaas, nothing lands on PVE for a project: the sandbox cluster belongs to the platform.
// It goes live only while its release gates hold (docs/managed-sandbox.md §3, admin/sandboxprovider.go).

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
)

// IsSandbox reports whether this is a sandbox provider (config.provider == "sandbox").
func (e *ExternalService) IsSandbox() bool { return e.Provider() == "sandbox" }

// SandboxOffSinceKey is the key of config.sandbox a platform run writes on its sandbox provider when it has switched
// sandboxes off, with the time (RFC 3339), and takes away when it builds them again (SandboxOffSince).
const SandboxOffSinceKey = "offSince"

// SandboxOffSince reports a sandbox provider with no placement, and since when: the run that switched sandboxes off
// has seen the last sandbox machine gone, taken the provider's identity away and written config.sandbox.offSince.
// Nothing of this provider is on a cluster, so its rows are ended without a call (sandbox.EndRowsOff) and a project
// attached to it can be deleted.
//
// Both halves are needed, and anything else is a provider WITH a placement: its cluster is asked, and one that
// answers 401, 403 or not at all fails the read or the delete with that error. A stored kubeconfig beside the mark
// (an operator pointed the row at a cluster by hand) is asked; a row without a kubeconfig and without the mark says
// nothing about a cluster and fails as an incomplete provider. Read the other way round, a cluster that stopped
// answering would have its rows ended and its namespaces left with a tenant's code running in them.
func (e *ExternalService) SandboxOffSince() (time.Time, bool) {
	if e == nil || !e.IsSandbox() || strings.TrimSpace(str(e.secretMap()["kubeconfig"])) != "" {
		return time.Time{}, false
	}
	sb, _ := e.Config["sandbox"].(map[string]any)
	since, err := time.Parse(time.RFC3339, str(sb[SandboxOffSinceKey]))
	return since, err == nil
}

// SandboxProxmoxServiceID is config.sandbox.proxmoxServiceId: the Proxmox provider whose config.sandbox pool holds this
// provider's workers. Its sync fences them (SB2b) and the release gates read them through it.
func (e *ExternalService) SandboxProxmoxServiceID() string {
	sb, _ := e.Config["sandbox"].(map[string]any)
	return str(sb["proxmoxServiceId"])
}

// SandboxQuotaKeys are the per-project sandbox quota keys (decision D10), stored on the project's quota document next
// to the Proxmox keys.
var SandboxQuotaKeys = []string{"sandboxes", "sandboxVcpus", "sandboxRamMb", "sandboxGpus"}

// SandboxProjectQuota resolves a project's sandbox quota key by key: the project's own value, else the provider's
// default (config.sandbox.projectQuota), else sandbox.DefaultProjectQuota. Never unlimited: an absent key falls back,
// it does not lift the limit.
func (e *ExternalService) SandboxProjectQuota(project map[string]any) sandbox.ProjectQuota {
	sb, _ := e.Config["sandbox"].(map[string]any)
	provider, _ := sb["projectQuota"].(map[string]any)
	d := sandbox.DefaultProjectQuota
	pick := func(key string, def int) int {
		for _, m := range []map[string]any{project, provider} {
			if v, ok := m[key]; ok {
				if n := intOf(v); n >= 0 {
					return n
				}
			}
		}
		return def
	}
	return sandbox.ProjectQuota{
		Sandboxes: pick("sandboxes", d.Sandboxes),
		VCPUs:     pick("sandboxVcpus", d.VCPUs),
		RAMMb:     pick("sandboxRamMb", d.RAMMb),
		GPUs:      pick("sandboxGpus", d.GPUs),
	}
}

// FunctionProjectQuota resolves a project's function quota key by key: the project's own value (its functionQuota
// document: functions, vcpus, ramMb), else the provider's default (config.sandbox.functions.projectQuota), else the
// built-in default. Never unlimited: an absent or negative key falls back, it does not lift the limit. The project's
// values live in a document of their own, never in its quota document: a key there that is not a sandbox key turns
// that document into a Proxmox quota, in which every absent key is unlimited.
func (e *ExternalService) FunctionProjectQuota(project map[string]any) sandbox.FunctionQuota {
	q := e.SandboxConfig().Functions.WithDefaults().ProjectQuota
	for key, dst := range map[string]*int{"functions": &q.Functions, "vcpus": &q.VCPUs, "ramMb": &q.RAMMb} {
		if v, ok := project[key]; ok {
			if n := intOf(v); n >= 0 {
				*dst = n
			}
		}
	}
	return q
}

func (e *ExternalService) SandboxRegion() string { return e.providerRegion() }

func mirrorCredential(password string) sandbox.RegistryCredential {
	if password == "" {
		return sandbox.RegistryCredential{}
	}
	return sandbox.RegistryCredential{User: sandbox.RegistryMirrorUser, Password: password}
}

// SandboxConfig assembles sandbox.Config: the decrypted kubeconfig (secret.kubeconfig) plus the
// config.sandbox block.
func (e *ExternalService) SandboxConfig() sandbox.Config {
	sb, _ := e.Config["sandbox"].(map[string]any)
	templates := map[string]sandbox.Template{}
	if ts, ok := sb["templates"].(map[string]any); ok {
		for name, raw := range ts {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			templates[name] = sandbox.Template{
				EgressMbps:  intOf(m["egressMbps"]),
				Image:       str(m["image"]),
				Description: str(m["description"]),
				CPU:         intOf(m["cpu"]),
				MemoryGiB:   intOf(m["memoryGiB"]),
				Command:     strList(m["command"]),
				StartCmd:    str(m["startCmd"]),
				ReadyCmd:    str(m["readyCmd"]),
				User:        str(m["user"]),
				Workdir:     str(m["workdir"]),
				StartAsRoot: m["startAsRoot"] == true,
			}
			if g, ok := m["gpu"].(map[string]any); ok && str(g["model"]) != "" {
				t := templates[name]
				t.GPU = &sandbox.GPURequest{Model: str(g["model"]), Count: intOf(g["count"])}
				templates[name] = t
			}
		}
	}
	limits, _ := sb["limits"].(map[string]any)
	bs, _ := sb["buildStorage"].(map[string]any)
	var abuse sandbox.AbusePolicy
	var rotation sandbox.RotationPolicy
	var startup sandbox.StartupConfig
	var build sandbox.BuildConfig
	var warming sandbox.WarmConfig
	var imports sandbox.ImportConfig
	decode := func(key string, dst any) { b, _ := json.Marshal(sb[key]); _ = json.Unmarshal(b, dst) }
	decode("startup", &startup)
	decode("build", &build)
	decode("warming", &warming)
	decode("import", &imports)
	// The functions block as it is written: enabled, the idle bounds, the per-function caps, the floor
	// (minInstances, maxMinInstances) and the default quota of a project. Nothing else is read from it.
	var functions sandbox.FunctionsConfig
	decode("functions", &functions)
	if b, err := json.Marshal(sb["abuse"]); err == nil {
		_ = json.Unmarshal(b, &abuse)
	}
	if b, err := json.Marshal(sb["rotation"]); err == nil {
		_ = json.Unmarshal(b, &rotation)
	}
	rotation.Kubeconfig = str(e.secretMap()["rotationKubeconfig"])
	return sandbox.Config{
		EgressMbps: intOf(sb["egressMbps"]), Abuse: abuse, Rotation: rotation,
		Startup: startup, Build: build, Warming: warming, Import: imports, Functions: functions,
		BuildStorage: sandbox.BuildStorage{
			Endpoint: str(bs["endpoint"]), PodEndpoint: str(bs["podEndpoint"]), Bucket: str(bs["bucket"]), Region: str(bs["region"]),
			AccessKey: str(e.secretMap()["buildStorageAccessKey"]), SecretKey: str(e.secretMap()["buildStorageSecretKey"]),
		},
		Kubeconfig:       str(e.secretMap()["kubeconfig"]),
		Shared:           str(sb["mode"]) == sandbox.ModeShared,
		Region:           e.SandboxRegion(),
		RuntimeClass:     str(sb["runtimeClass"]),
		Templates:        templates,
		GPUModels:        strList(sb["gpuModels"]),
		Envd:             sb["envd"] == true,
		Domain:           str(sb["domain"]),
		RegistryPrune:    str(sb["registryPrune"]),
		ImageAdoption:    str(sb["imageAdoption"]),
		TemplateRegistry: str(sb["templateRegistry"]),
		RegistryCA:       str(sb["registryCa"]),
		ProxyWakeToken:   str(e.secretMap()["proxyWakeToken"]),
		// The functions' own bearer, never the one above: proxyWakeToken staying empty keeps autoResume refused.
		FunctionWakeToken: str(e.secretMap()["functionWakeToken"]),
		// The public proxy's bearer: good only for functions served on the public address.
		FunctionPublicWakeToken: str(e.secretMap()["functionPublicWakeToken"]),
		RegistryGC: sandbox.RegistryCredential{
			User: str(e.secretMap()["registryGcUser"]), Password: str(e.secretMap()["registryGcPassword"]),
		},
		// secret.registryMirror: the password of the registry's fixed "mirror" account (installer stage 60).
		RegistryMirror: mirrorCredential(str(e.secretMap()["registryMirror"])),
		Limits: sandbox.Limits{
			MaxCPU:                intOf(limits["maxCpu"]),
			MaxMemoryGiB:          intOf(limits["maxMemoryGiB"]),
			MaxGPUs:               intOf(limits["maxGpus"]),
			MaxTimeoutSeconds:     intOf(limits["maxTimeoutSeconds"]),
			DefaultTimeoutSeconds: intOf(limits["defaultTimeoutSeconds"]),
			MaxConcurrent:         intOf(limits["maxConcurrent"]),
			MaxConcurrentGPUs:     intOf(limits["maxConcurrentGpus"]),
		},
	}
}
