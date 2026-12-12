package server

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

type dockerManagement interface {
	CatalogTemplates(context.Context, string) (adapters.List[string], error)
	Volumes(context.Context, string) (adapters.List[adapters.DockerVolume], error)
	VolumeVersion(context.Context, string, bool) (string, error)
	ChangeVolume(context.Context, string, string, string) (adapters.Reference, error)
	DeploymentVersion(context.Context, string, string) (string, error)
	Deploy(context.Context, string, string, bool, string) (adapters.Reference, error)
	SettingsVersion(context.Context) (string, error)
	DockerIPAMVersion(context.Context, map[string]any) (string, error)
	UpdateDockerIPAM(context.Context, map[string]any, string) (adapters.Reference, error)
	UpdateSettings(context.Context, map[string]string) (adapters.Reference, error)
	Images(context.Context, string) (adapters.List[adapters.DockerImage], error)
	ImageVersion(context.Context, string, bool) (string, error)
	PullImage(context.Context, string) (adapters.Reference, error)
	RemoveImage(context.Context, string) (adapters.Reference, error)
	AutostartVersion(context.Context, string) (string, error)
	SetAutostart(context.Context, string, bool, int) (adapters.Reference, error)
	Templates(context.Context, string) (adapters.List[string], error)
	TemplateVersion(context.Context, string) (string, error)
	TemplateSaveVersion(context.Context, map[string]any, map[string]string) (string, error)
	SaveTemplateFields(context.Context, map[string]any, map[string]string, string) (adapters.Reference, error)
	DeleteTemplate(context.Context, string) (adapters.Reference, error)
	NetworkVersion(context.Context, string, string) (string, error)
	ChangeNetwork(context.Context, string, string, catalog.DockerBridgeConfig, string) (adapters.Reference, error)
}

var errDockerManagement = errors.New("Docker management adapter unavailable")

func (s *Server) dockerVersion(ctx context.Context, op operation) (string, error) {
	d, ok := s.Docker.(dockerManagement)
	if op.a.ID == "docker.container.update_image" {
		target, _ := op.input["target"].(string)
		// All grants in this plan share the container's exact attachment snapshot.
		if version := op.versions[target]; version != "" {
			return version, nil
		}
		if source, ok := d.(interface {
			ImageUpdateVersion(context.Context, string, []string) (string, error)
		}); ok {
			version, err := source.ImageUpdateVersion(ctx, target, op.targets)
			if errors.Is(err, adapters.ErrImageNetworkScope) {
				return "", errDockerProviderScope
			}
			return version, err
		}
		// Older adapters can plan a container-only update. They cannot attest
		// to any user-defined network requested by the caller.
		if len(op.targets) != 1 {
			return "", errDockerProviderScope
		}
	}
	if !ok {
		return "", errDockerManagement
	}
	target, _ := op.input["target"].(string)
	switch op.a.ID {
	case "docker.settings.ipam.update":
		return d.DockerIPAMVersion(ctx, op.input)
	case "docker.template.save":
		secrets, err := s.templateCredentials(op, false)
		if err != nil {
			return "", err
		}
		return d.TemplateSaveVersion(ctx, op.input, secrets)
	case "docker.container.create", "docker.container.update", "docker.container.update_image":
		return d.DeploymentVersion(ctx, op.a.ID, target)
	}
	switch op.a.Target {
	case "host":
		return d.SettingsVersion(ctx)
	case "volume":
		return d.VolumeVersion(ctx, target, op.a.ID == "docker.volume.create")
	case "image":
		return d.ImageVersion(ctx, target, op.a.ID == "docker.image.pull")
	case "network":
		return d.NetworkVersion(ctx, target, op.a.ID)
	case "template":
		return d.TemplateVersion(ctx, target)
	case "container":
		return d.AutostartVersion(ctx, target)
	}
	return "", errDockerManagement
}
func (s *Server) dockerManagementRead(ctx context.Context, op operation) (any, error) {
	if op.a.ID == "docker.container.list" {
		source, ok := s.Docker.(interface {
			Containers(context.Context) (adapters.List[adapters.DockerContainer], error)
		})
		if !ok {
			return nil, errDockerManagement
		}
		return source.Containers(ctx)
	}
	if op.a.ID == "docker.container.inspect" {
		source, ok := s.Docker.(interface {
			InspectDocument(context.Context, string) (json.RawMessage, error)
		})
		if !ok {
			return nil, errDockerManagement
		}
		id := op.targets[0]
		doc, e := source.InspectDocument(ctx, id)
		var key struct{ ID string }
		if e != nil || json.Unmarshal(doc, &key) != nil || key.ID != id {
			return nil, errDockerManagement
		}
		return doc, nil
	}
	d, ok := s.Docker.(dockerManagement)
	if !ok {
		return nil, errDockerManagement
	}
	target, _ := op.input["target"].(string)
	switch op.a.ID {
	case "docker.volume.list":
		return scopedList(ctx, target, d.Volumes, func(v adapters.DockerVolume) string { return v.Name })
	case "docker.image.list":
		return scopedList(ctx, target, d.Images, func(i adapters.DockerImage) string { return i.ID })
	case "docker.template.catalog.list":
		return scopedList(ctx, target, d.CatalogTemplates, nameOf)
	case "docker.template.list":
		return scopedList(ctx, target, d.Templates, nameOf)
	}
	return nil, errDockerManagement
}

var dockerConfigKeys = map[string]string{
	"enabled":               "DOCKER_ENABLED",
	"stop_timeout":          "DOCKER_TIMEOUT",
	"pid_limit":             "DOCKER_PID_LIMIT",
	"log_rotation":          "DOCKER_LOG_ROTATION",
	"log_size":              "DOCKER_LOG_SIZE",
	"log_files":             "DOCKER_LOG_FILES",
	"preserve_networks":     "DOCKER_USER_NETWORKS",
	"data_root_mode":        "DOCKER_IMAGE_TYPE",
	"data_root_path":        "DOCKER_IMAGE_FILE",
	"image_size_gb":         "DOCKER_IMAGE_SIZE",
	"storage_driver":        "DOCKER_BACKINGFS",
	"appdata_path":          "DOCKER_APP_CONFIG_PATH",
	"custom_network_driver": "DOCKER_NETWORK_TYPE",
	"host_access":           "DOCKER_ALLOW_ACCESS",
}

func (s *Server) dockerManagementChange(ctx context.Context, op operation) (adapters.Reference, error) {
	d, ok := s.Docker.(dockerManagement)
	if !ok {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	target, _ := op.input["target"].(string)
	switch op.a.ID {
	case "docker.container.create", "docker.container.update", "docker.container.update_image":
		start, _ := op.input["start"].(bool)
		return d.Deploy(ctx, op.a.ID, target, start, op.versions[op.targets[0]])
	case "docker.settings.ipam.update":
		return d.UpdateDockerIPAM(ctx, op.input, op.versions[op.targets[0]])
	case "docker.settings.update":
		changes := map[string]string{}
		for k, native := range dockerConfigKeys {
			switch v := op.input[k].(type) {
			case float64:
				changes[native] = strconv.Itoa(int(v))
			case string:
				if k == "data_root_mode" && v == "btrfs" {
					v = ""
				}
				if k == "custom_network_driver" {
					if v == "ipvlan" {
						v = "1"
					} else {
						v = ""
					}
				}
				changes[native] = v
			case bool:
				if k == "preserve_networks" {
					if v {
						changes[native] = "preserve"
					} else {
						changes[native] = "remove"
					}
				} else if k == "host_access" && !v {
					changes[native] = ""
				} else if v {
					changes[native] = "yes"
				} else {
					changes[native] = "no"
				}
			}
		}
		return d.UpdateSettings(ctx, changes)
	case "docker.image.pull":
		return d.PullImage(ctx, target)
	case "docker.volume.create", "docker.volume.remove":
		return d.ChangeVolume(ctx, op.a.ID, target, op.versions[op.targets[0]])
	case "docker.image.remove":
		return d.RemoveImage(ctx, target)
	case "docker.autostart.update":
		wait, _ := op.input["wait_seconds"].(float64)
		return d.SetAutostart(ctx, target, op.input["enabled"].(bool), int(wait))
	case "docker.template.save":
		secrets, err := s.templateCredentials(op, true)
		if err != nil {
			return adapters.Reference{}, err
		}
		return d.SaveTemplateFields(ctx, op.input, secrets, op.versions[op.targets[0]])
	case "docker.template.delete":
		return d.DeleteTemplate(ctx, target)
	}
	if strings.HasPrefix(op.a.ID, "docker.network.") {
		return d.ChangeNetwork(ctx, op.a.ID, target, catalog.DockerBridgeConfigFromInput(op.input), op.versions[op.targets[0]])
	}
	return adapters.Reference{}, adapters.ErrNotApplied
}
