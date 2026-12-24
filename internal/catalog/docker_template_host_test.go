package catalog

import "testing"

func targetsErr(a Action, in M) error {
	_, err := a.Targets(in)
	return err
}

func TestTemplateSaveHostNetworkCommandAndMounts(t *testing.T) {
	save, ok := Find("docker.template", "save")
	if !ok {
		t.Fatal("docker.template.save missing")
	}
	okInputs := []M{
		{"target": "proxy", "repository": "alpine/socat:latest", "network": "host"},
		{"target": "proxy", "network": "host"},
		{"target": "proxy", "network": "host", "extra_params": "--restart=unless-stopped"},
		{"target": "proxy", "network": "host", "extra_params": "--restart=on-failure:5"},
		{"target": "proxy", "network": "host", "extra_params": "--security-opt seccomp=unconfined --security-opt systempaths=unconfined --restart=unless-stopped"},
		{"target": "proxy", "network": "host", "extra_params": "--security-opt=apparmor=unconfined"},
		{"target": "proxy", "network": "host", "post_args": "TCP-LISTEN:17890,fork,reuseaddr,bind=0.0.0.0 TCP:127.0.0.1:7890"},
		{"target": "proxy", "network": "host", "config": []any{M{"type": "path", "target": "/etc/localtime", "value": "/etc/localtime", "mode": "ro"}}},
		{"target": "proxy", "network": "host", "config": []any{M{"type": "path", "target": "/var/run/docker.sock", "value": "/var/run/docker.sock"}}},
		{"target": "proxy", "network": "host", "config": []any{M{"type": "device", "target": "/dev/dri", "value": "/dev/dri"}}},
		{"target": "proxy", "network": "host", "config": []any{M{"type": "device", "target": "/dev/dri", "value": "/dev/dri:/dev/dri:rwm"}}},
	}
	for _, in := range okInputs {
		if err := targetsErr(save, in); err != nil {
			t.Errorf("rejected valid input %v: %v", in, err)
		}
	}
	bad := []M{
		{"target": "proxy", "repository": "img:1", "network": "host", "extra_params": "--restart=bad"},
		{"target": "proxy", "repository": "img:1", "network": "host", "extra_params": "--security-opt"},
		{"target": "proxy", "repository": "img:1", "network": "host", "extra_params": "--security-opt=bad"},
		{"target": "proxy", "repository": "img:1", "network": "host", "extra_params": "--privileged"},
		{"target": "proxy", "repository": "img:1", "network": "host", "extra_params": "--cap-add=NET_ADMIN"},
		{"target": "proxy", "repository": "img:1", "network": "host", "post_args": "bad\x00cmd"},
		{"target": "proxy", "repository": "img:1", "network": "host", "post_args": "<script>"},
		{"target": "proxy", "repository": "img:1", "network": "host", "config": []any{M{"type": "path", "target": "/data", "value": "relative"}}},
		{"target": "proxy", "repository": "img:1", "network": "host", "config": []any{M{"type": "path", "target": "/data", "value": "/mnt/source", "mode": "rwx"}}},
		{"target": "proxy", "repository": "img:1", "network": "host", "config": []any{M{"type": "device", "target": "/dev/dri", "value": "example"}}},
		{"target": "proxy", "repository": "img:1", "network": "host", "config": []any{M{"type": "device", "target": "/dev/dri", "value": "/dev/dri:bad"}}},
		{"target": "proxy", "repository": "img:1", "network": "container:peer"},
		{"target": "proxy", "repository": "img:1", "network": "custom-net"},
	}
	for _, in := range bad {
		if err := targetsErr(save, in); err == nil {
			t.Errorf("accepted invalid input %v", in)
		}
	}
}
