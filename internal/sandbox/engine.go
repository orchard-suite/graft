package sandbox

// A template's image is the estate's layers on Graft's base (ORC-0075), and
// it is built on whatever Graft was released when its estate last built
// it. The engine in it must speak the same contract as the Graft that runs
// the session, or the runner Graft asks for will not run. So a sandbox
// whose engine starts from an image other than Graft's own runs Graft's
// own binary there: an init container from Graft's image copies it into
// the pod, and the engine's commands call that copy. The template's image
// gives the agent its tools and instructions; Graft gives the engine.
const (
	// ownGraftContainer copies Graft's binary into the pod.
	ownGraftContainer = "graft-own"
	// ownGraftVolume holds the copy, and ownGraftDir is where it is
	// mounted in both containers. The volume lives in memory: under a VM
	// runtime such as Kata, a disk-backed emptyDir is a separate folder in
	// each container, so the engine would see an empty one. ownGraftSize
	// bounds it to the binary with room to grow.
	ownGraftVolume = "graft-own"
	ownGraftSize   = "64Mi"
	ownGraftDir    = "/opt/graft-own"
	// imageGraft is where Graft's image keeps its binary.
	imageGraft = "/usr/local/bin/graft"
)

// ownGraft is the path of the copied binary in the engine.
const ownGraft = ownGraftDir + "/graft"

// onOwnEngine starts the engine container from image and, when that is not
// own (Graft's own image), makes it run own's Graft binary. An empty image
// or own leaves the engine as the template made it.
func onOwnEngine(pod, engine map[string]any, image, own string) {
	if image == "" {
		return
	}
	engine["image"] = image
	if own == "" || image == own {
		return
	}
	spec, _ := pod["spec"].(map[string]any)
	volumes, _ := spec["volumes"].([]any)
	spec["volumes"] = append(volumes, map[string]any{"name": ownGraftVolume, "emptyDir": map[string]any{"medium": "Memory", "sizeLimit": ownGraftSize}})
	mount := map[string]any{"name": ownGraftVolume, "mountPath": ownGraftDir}
	inits, _ := spec["initContainers"].([]any)
	spec["initContainers"] = append(inits, map[string]any{
		"name":         ownGraftContainer,
		"image":        own,
		"command":      []any{"cp", imageGraft, ownGraft},
		"volumeMounts": []any{mount},
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "10m", "memory": "16Mi"},
			"limits":   map[string]any{"cpu": "100m", "memory": "64Mi"},
		},
	})
	mounts, _ := engine["volumeMounts"].([]any)
	engine["volumeMounts"] = append(mounts, map[string]any{"name": ownGraftVolume, "mountPath": ownGraftDir, "readOnly": true})
	engine["command"] = ownCommand(engine["command"])
	engine["args"] = ownCommand(engine["args"])
	for _, probe := range []string{"readinessProbe", "livenessProbe", "startupProbe"} {
		if p, ok := engine[probe].(map[string]any); ok {
			if exec, ok := p["exec"].(map[string]any); ok {
				exec["command"] = ownCommand(exec["command"])
			}
		}
	}
}

// ownCommand is a command line with each word that calls Graft by name or
// by its image path calling the copy instead.
func ownCommand(v any) any {
	words, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(words))
	for i, w := range words {
		if w == "graft" || w == imageGraft {
			w = ownGraft
		}
		out[i] = w
	}
	return out
}
