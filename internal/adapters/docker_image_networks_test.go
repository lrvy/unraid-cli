package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const imageNetworkAction = "docker.container.update_image"

type imageTestIPAM struct{ IPv4Address, IPv6Address string }

type imageNetworkEndpoint struct {
	IPAMConfig *imageTestIPAM
	MacAddress string
	NetworkID  string
	Aliases    []string
	GwPriority int
	pinnedID   string // NetworkID provided at create time, before Engine starts the endpoint.
}

type imageNetworkRow struct {
	writableLayer                          string
	id, name, mode, state, image, hostname string
	sysctls                                map[string]string
	labels                                 map[string]string
	networks                               map[string]imageNetworkEndpoint
}

type imageNetworkEngine struct {
	ipv6Enabled, ipv6Only                          bool
	createdMode                                    string
	t                                              *testing.T
	storeDir                                       string
	networks                                       map[string]string
	rows                                           map[string]*imageNetworkRow
	original, candidate                            string
	localImage, newImage                           string
	fault                                          string
	conflict                                       bool
	stops, creates, starts, pulls, candidateStarts int
	writeRequests                                  int
	cancel                                         context.CancelFunc
	canceled                                       bool
}

func (f *imageNetworkEngine) attachOutside(c *imageNetworkRow) {
	f.networks["outside"] = strings.Repeat("7", 64)
	c.networks["outside"] = imageNetworkEndpoint{NetworkID: f.networks["outside"], Aliases: []string{"external"}}
}

func (f *imageNetworkEngine) networkName(key string) string {
	for name, id := range f.networks {
		if key == name || key == id || (key == "default" && name == "bridge") {
			return name
		}
	}
	return ""
}

func (c *imageNetworkRow) endpointID(network string) string {
	return c.id[:63] + c.networks[network].NetworkID[:1]
}

var imageTestIPv6 = map[string]string{"frontend": "fd42:18::", "backend": "fd42:19::", "outside": "fd42:20::"}

var imageTestSubnets = map[string]string{"bridge": "172.17.0.", "frontend": "172.18.0.", "backend": "172.19.0.", "outside": "172.20.0."}

func (f *imageNetworkEngine) addresses(c *imageNetworkRow, name string) (string, string) {
	ip, mac := imageTestSubnets[name]+"2", "02:42:ac:11:00:02"
	if c.id != f.original {
		ip, mac = imageTestSubnets[name]+"3", "02:42:ac:11:00:03"
	}
	ep := c.networks[name]
	if ep.IPAMConfig != nil && ep.IPAMConfig.IPv4Address != "" {
		ip = ep.IPAMConfig.IPv4Address
	}
	if ep.MacAddress != "" {
		mac = ep.MacAddress
	}
	return ip, mac
}

func (f *imageNetworkEngine) ipv6Address(c *imageNetworkRow, name string) string {
	if cfg := c.networks[name].IPAMConfig; cfg != nil && cfg.IPv6Address != "" {
		return cfg.IPv6Address
	}
	if c.id == f.original {
		if f.fault == "v6-static-to-dynamic" && name == "backend" {
			// Reconfiguring the endpoint can leave its allocated address the same.
			return imageTestIPv6[name] + "55"
		}
		return imageTestIPv6[name] + "2"
	}
	if f.fault == "v6-outside-pool" && name == "backend" {
		return "fd42:ffff::3"
	}
	return imageTestIPv6[name] + "3"
}

func (f *imageNetworkEngine) networkInspect(name string) *http.Response {
	members := map[string]any{}
	for _, c := range f.rows {
		if _, ok := c.networks[name]; !ok || c.state != "running" {
			continue
		}
		ip, mac := f.addresses(c, name)
		member := map[string]string{"Name": c.name, "EndpointID": c.endpointID(name), "IPv4Address": ip + "/24", "MacAddress": mac}
		if f.ipv6Only && f.fault != "unexpected-member-ipv4" {
			member["IPv4Address"] = ""
		}
		if f.ipv6Enabled {
			member["IPv6Address"] = f.ipv6Address(c, name) + "/64"
			if c.id == f.candidate && name == "backend" {
				switch f.fault {
				case "v6-lost":
					delete(member, "IPv6Address")
				case "v6-wrong-prefix":
					member["IPv6Address"] = f.ipv6Address(c, name) + "/80"
				case "v4-lost":
					delete(member, "IPv4Address")
				case "v4-wrong-prefix":
					member["IPv4Address"] = ip + "/27"
				case "v4-member-mismatch":
					member["IPv4Address"] = imageTestSubnets[name] + "99/24"
				case "v6-member-mismatch":
					member["IPv6Address"] = imageTestIPv6[name] + "99/64"
				}
			}
		}
		members[c.id] = member
	}
	if name == "backend" && (f.conflict || f.fault == "v6-disabled-peer") {
		peer := strings.Repeat("8", 64)
		member := map[string]string{"Name": "peer", "EndpointID": peer, "IPv4Address": imageTestSubnets[name] + "99/24", "MacAddress": "02:42:aa:bb:cc:55"}
		switch f.fault {
		case "v6-disabled-peer":
			member["MacAddress"] = "02:42:aa:bb:cc:99"
			member["IPv6Address"] = ""
		case "v6-ownership-conflict", "v6-stopped-cutover-conflict":
			member["MacAddress"] = "02:42:aa:bb:cc:99"
			member["IPv6Address"] = imageTestIPv6[name] + "55/64"
		}
		members[peer] = member
	}
	pools := []map[string]string{{"Subnet": imageTestSubnets[name] + "0/24", "Gateway": imageTestSubnets[name] + "1"}}
	if f.ipv6Enabled {
		pools = append(pools, map[string]string{"Subnet": imageTestIPv6[name] + "/64", "Gateway": imageTestIPv6[name] + "1"})
	}
	record := map[string]any{"Id": f.networks[name], "Name": name, "Driver": "bridge", "Scope": "local", "EnableIPv6": f.ipv6Enabled, "Containers": members}
	if f.ipv6Only {
		record["EnableIPv4"] = false
	}
	if f.fault == "enabled-without-ipv4-pool" {
		record["EnableIPv4"] = true
	}
	if (f.ipv6Only && f.fault != "disabled-with-ipv4-pool") || f.fault == "enabled-without-ipv4-pool" || f.fault == "implicit-without-ipv4-pool" {
		pools = pools[1:]
	}
	record["IPAM"] = map[string]any{"Driver": "default", "Config": pools}
	return dockerResponse(200, record)
}

func (f *imageNetworkEngine) endpoints(c *imageNetworkRow, persisted bool) map[string]any {
	networks := map[string]any{}
	for name, ep := range c.networks {
		// EndpointID, allocated addresses and DNSNames are Engine outputs.
		endpoint := map[string]any{"Aliases": ep.Aliases, "NetworkID": ep.NetworkID, "GwPriority": ep.GwPriority, "IPAMConfig": ep.IPAMConfig, "MacAddress": ep.MacAddress}
		if c.state == "created" {
			endpoint["NetworkID"] = ep.pinnedID
		}
		if persisted {
			endpoint["DesiredMacAddress"] = ep.MacAddress
			endpoint["IPAMOperational"] = false
		}
		if c.state == "running" {
			endpoint["EndpointID"] = c.endpointID(name)
			if f.ipv6Enabled {
				endpoint["IPv6Gateway"] = imageTestIPv6[name] + "1"
				endpoint["GlobalIPv6Address"] = f.ipv6Address(c, name)
				endpoint["GlobalIPv6PrefixLen"] = 64
				if c.id == f.candidate && name == "backend" {
					switch f.fault {
					case "v6-lost":
						delete(endpoint, "GlobalIPv6Address")
						delete(endpoint, "GlobalIPv6PrefixLen")
					case "v6-wrong-prefix":
						endpoint["GlobalIPv6PrefixLen"] = 80
					}
				}
			}
			if name != "none" {
				endpoint["IPAddress"], endpoint["MacAddress"] = f.addresses(c, name)
				endpoint["IPPrefixLen"] = 24
				endpoint["Gateway"] = imageTestSubnets[name] + "1"
				if f.ipv6Only {
					endpoint["IPAddress"], endpoint["IPPrefixLen"], endpoint["Gateway"] = "", 0, ""
					if f.fault == "unexpected-ipv4-gateway" {
						endpoint["Gateway"] = imageTestSubnets[name] + "1"
					}
				}
				if c.id == f.candidate && name == "backend" {
					switch f.fault {
					case "v4-lost":
						delete(endpoint, "IPAddress")
						delete(endpoint, "IPPrefixLen")
					case "v4-wrong-prefix":
						endpoint["IPPrefixLen"] = 27
					}
				}
			}
			if name != "bridge" && name != "none" {
				names := append([]string{c.name, c.id[:12]}, ep.Aliases...)
				if !slices.Contains(names, c.hostname) {
					names = append(names, c.hostname)
				}
				endpoint["DNSNames"] = names
			}
		}
		networks[name] = endpoint
	}
	return networks
}

func (f *imageNetworkEngine) persist(c *imageNetworkRow) {
	f.t.Helper()
	path := filepath.Join(f.storeDir, c.id, "config.v2.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"ID": c.id, "NetworkSettings": map[string]any{"Networks": f.endpoints(c, true)}})
	if err != nil {
		f.t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *imageNetworkEngine) inspect(c *imageNetworkRow) *http.Response {
	host := map[string]any{"NetworkMode": c.mode}
	if c.sysctls != nil {
		host["Sysctls"] = c.sysctls
	}
	return dockerResponse(200, map[string]any{
		"Id": c.id, "Name": "/" + c.name, "Image": c.image,
		"Config": map[string]any{"Labels": c.labels, "Image": c.image, "Hostname": c.hostname},
		"State":  map[string]string{"Status": c.state}, "HostConfig": host,
		"NetworkSettings": map[string]any{"Networks": f.endpoints(c, false)},
	})
}

func (f *imageNetworkEngine) decode(r *http.Request, dst any) {
	f.t.Helper()
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		f.t.Fatal(err)
	}
}

func (f *imageNetworkEngine) attach(c *imageNetworkRow, key string, raw json.RawMessage) bool {
	var ep imageNetworkEndpoint
	if len(raw) > 0 {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			f.t.Fatal(err)
		}
		for _, generated := range []string{"EndpointID", "IPAddress", "Gateway", "DNSNames", "GlobalIPv6Address", "GlobalIPv6PrefixLen", "IPv6Gateway"} {
			if value := fields[generated]; len(value) != 0 && string(value) != "null" && string(value) != `""` {
				f.t.Fatalf("replayed Engine-generated %s=%s", generated, value)
			}
		}
		if err := json.Unmarshal(raw, &ep); err != nil {
			f.t.Fatal(err)
		}
	}
	name := f.networkName(key)
	if name == "" || (ep.NetworkID != "" && ep.NetworkID != f.networks[name]) || (name == "bridge" && len(ep.Aliases) > 0) {
		return false
	}
	ep.pinnedID = ep.NetworkID
	ep.NetworkID = f.networks[name]
	c.networks[name] = ep
	return true
}

func (f *imageNetworkEngine) request(r *http.Request) (*http.Response, error) {
	const ref = "busybox:latest"
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if r.Method != http.MethodGet {
		f.writeRequests++
	}
	path := r.URL.Path
	q := r.URL.Query()
	switch {
	case r.Method == "GET" && path == "/info":
		return dockerResponse(200, map[string]string{"DockerRootDir": "/var/lib/docker"}), nil
	case r.Method == "GET" && path == "/images/"+ref+"/json":
		return dockerResponse(200, map[string]any{"Id": f.localImage, "RepoTags": []string{ref}, "RepoDigests": []string{"busybox@" + f.localImage}}), nil
	case r.Method == "POST" && path == "/images/create":
		f.pulls++
		f.localImage = f.newImage
		return pullCompleted(f.newImage, ref), nil
	case strings.HasPrefix(path, "/networks/"):
		key, op, _ := strings.Cut(strings.TrimPrefix(path, "/networks/"), "/")
		name := f.networkName(key)
		if name == "" {
			return dockerResponse(404, nil), nil
		}
		if r.Method == "GET" && op == "" {
			if name == "outside" {
				f.t.Fatal("inspected unapproved network", key)
			}
			return f.networkInspect(name), nil
		}
		if r.Method == "POST" && op == "connect" {
			var body struct {
				Container      string
				EndpointConfig json.RawMessage
			}
			f.decode(r, &body)
			if body.Container == "peer" || body.Container == strings.Repeat("8", 64) {
				f.t.Fatal("modified peer attachment")
			}
			c := f.rows[body.Container]
			if c == nil || c.id != f.candidate || !f.attach(c, key, body.EndpointConfig) {
				return dockerResponse(400, nil), nil
			}
			f.persist(c)
			return dockerResponse(200, nil), nil
		}
	case r.Method == "POST" && path == "/containers/create":
		var body struct {
			Image, Hostname  string
			Labels           map[string]string
			HostConfig       struct{ NetworkMode string }
			NetworkingConfig struct{ EndpointsConfig map[string]json.RawMessage }
		}
		f.decode(r, &body)
		c := &imageNetworkRow{id: f.candidate, name: q.Get("name"), mode: body.HostConfig.NetworkMode, state: "created",
			image: body.Image, hostname: body.Hostname, labels: body.Labels, networks: map[string]imageNetworkEndpoint{}}
		if c.hostname == "" {
			c.hostname = c.id[:12]
		}
		if !f.attach(c, c.mode, nil) {
			return dockerResponse(400, nil), nil
		}
		for key, ep := range body.NetworkingConfig.EndpointsConfig {
			if !f.attach(c, key, ep) {
				return dockerResponse(400, nil), nil
			}
		}
		if f.createdMode != "" {
			c.mode = f.createdMode
		}
		if f.fault == "alias-at-create" {
			ep := c.networks["backend"]
			ep.Aliases = nil
			c.networks["backend"] = ep
		}
		f.creates++
		f.rows[c.id] = c
		f.persist(c)
		return dockerResponse(201, map[string]string{"Id": c.id}), nil
	case strings.HasPrefix(path, "/containers/"):
		key, op, _ := strings.Cut(strings.TrimPrefix(path, "/containers/"), "/")
		if r.Method != http.MethodGet && (key == strings.Repeat("8", 64) || key == "peer") {
			f.t.Fatal("modified peer container", r.Method, path)
		}
		var c *imageNetworkRow
		for _, row := range f.rows {
			if row.id == key || row.name == key {
				c = row
			}
		}
		if c == nil {
			return dockerResponse(404, nil), nil
		}
		if c.id == f.candidate && c.networks["outside"].NetworkID != "" && (op == "stop" || r.Method == http.MethodDelete) {
			f.t.Fatal("modified candidate attached to an unapproved network", r.Method, path)
		}
		switch {
		case r.Method == "GET" && op == "json":
			if f.fault == "cancel-after-create" && c.id == f.original && f.creates != 0 && !f.canceled {
				f.canceled = true
				f.cancel()
				return nil, r.Context().Err()
			}
			return f.inspect(c), nil
		case r.Method == "POST" && op == "rename":
			c.name = q.Get("name")
			if f.fault == "outside-at-rename" && c.id == f.original && strings.HasPrefix(c.name, "unraid-cli-old-") {
				f.attachOutside(c)
			}
			if f.fault == "v6-stopped-cutover-conflict" && c.id == f.candidate && c.name == "demo" {
				// The original and the candidate are both stopped when another endpoint takes the IPv6 address.
				f.conflict = true
			}
			if f.fault == "rollback-lost-rename" && c.id == f.original && c.name == "demo" {
				f.persist(c)
				return nil, io.ErrUnexpectedEOF
			}
		case r.Method == "POST" && op == "stop":
			if c.id == f.original {
				f.stops++
			}
			c.state = "exited"
		case r.Method == "POST" && op == "start":
			if c.id == f.candidate && f.fault == "v6-start-rejected" {
				f.candidateStarts++
				return dockerResponse(500, nil), nil
			}
			c.state = "running"
			if c.id == f.original {
				f.starts++
			} else {
				f.candidateStarts++
			}
			if c.id == f.candidate && f.fault == "outside-on-candidate" {
				f.attachOutside(c)
			}
			if c.id == f.candidate && (f.fault == "alias-at-start" || f.fault == "rollback-lost-rename") {
				ep := c.networks["backend"]
				ep.Aliases = nil
				c.networks["backend"] = ep
			}
		case r.Method == "DELETE" && op == "":
			if c.state == "running" || q.Get("force") != "false" || q.Get("v") != "false" {
				f.t.Fatal("unsafe container deletion", path, q)
			}
			if c.id == f.original && f.fault == "remove-rejected" {
				return dockerResponse(409, nil), nil
			}
			c.writableLayer = ""
			delete(f.rows, c.id)
			if err := os.Remove(filepath.Join(f.storeDir, c.id, "config.v2.json")); err != nil {
				f.t.Fatal(err)
			}
			if c.id == f.original && f.fault == "remove-lost-response" {
				return nil, io.ErrUnexpectedEOF
			}
			return dockerResponse(204, nil), nil
		default:
			f.t.Fatalf("unexpected %s %s", r.Method, path)
		}
		f.persist(c)
		return dockerResponse(204, nil), nil
	}
	f.t.Fatalf("unexpected %s %s", r.Method, path)
	return nil, nil
}

func TestDockerUpdateImageRetainsNetworks(t *testing.T) {
	for _, tt := range []struct {
		name, mode    string
		attachments   map[string][]string
		fault         string
		static        bool
		hostname      string
		initialState  string
		dualStack     bool
		ipv6Only      bool
		rejectPlan    bool
		createdMode   string
		grantNetworks []string // nil grants each attached custom network
	}{
		{name: "IPv6-only running dynamic endpoint", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, ipv6Only: true},
		{name: "IPv6-only running static endpoint", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, ipv6Only: true, static: true},
		{name: "IPv6-only stopped static endpoint stays stopped", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, ipv6Only: true, static: true, initialState: "exited"},
		{name: "IPv6-only rejects leftover IPv4 gateway", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, ipv6Only: true, fault: "unexpected-ipv4-gateway", rejectPlan: true},
		{name: "IPv6-only rejects IPv4 shown in network membership", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, ipv6Only: true, fault: "unexpected-member-ipv4", rejectPlan: true},
		{name: "IPv6-only rejects IPv4 pool when IPv4 disabled", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, ipv6Only: true, initialState: "exited", fault: "disabled-with-ipv4-pool", rejectPlan: true},
		{name: "dual-stack stopped requires enabled IPv4 pool", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, dualStack: true, initialState: "exited", fault: "enabled-without-ipv4-pool", rejectPlan: true},
		{name: "dual-stack stopped requires implicit IPv4 pool", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, dualStack: true, initialState: "created", fault: "implicit-without-ipv4-pool", rejectPlan: true},
		{name: "dual-stack preflight rejects stopped fixed IPv6 with disabled loopback", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, initialState: "exited", dualStack: true, static: true, fault: "v6-sysctl", rejectPlan: true},
		{name: "dual-stack stopped original retains identity on late IPv6 conflict", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, initialState: "exited", dualStack: true, static: true, fault: "v6-stopped-cutover-conflict"},
		{name: "dual-stack created original retains identity on late IPv6 conflict", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, initialState: "created", dualStack: true, static: true, fault: "v6-stopped-cutover-conflict"},
		{name: "dual-stack dynamic target shares bridge with IPv4-only peer", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, dualStack: true, fault: "v6-disabled-peer"},
		{name: "dual-stack fixed target shares bridge with IPv4-only peer", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, dualStack: true, static: true, fault: "v6-disabled-peer"},
		{name: "dual-stack candidate loses IPv4 alone", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v4-lost"},
		{name: "dual-stack candidate reports wrong IPv4 prefix", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v4-wrong-prefix"},
		{name: "dual-stack member IPv4 disagrees with inspect", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v4-member-mismatch"},
		{name: "dual-stack rollback leaves externally attached candidate intact", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "outside-on-candidate"},
		{name: "dual-stack rollback keeps externally attached original stopped", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "outside-at-rename"},
		{name: "dual-stack dynamic addresses on two bridges", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true},
		{name: "dual-stack fixed v4 v6 and MAC on two bridges", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, static: true},
		{name: "dual-stack created with fixed addresses stays stopped", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, dualStack: true, static: true, initialState: "created"},
		{name: "dual-stack failed start restores static endpoints", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, static: true, fault: "v6-start-rejected"},
		{name: "dual-stack fixed IPv6 claimed after approval", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, dualStack: true, static: true, fault: "v6-ownership-conflict"},
		{name: "dual-stack dynamic IPv6 lost on secondary", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v6-lost"},
		{name: "dual-stack secondary reports wrong prefix length", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v6-wrong-prefix"},
		{name: "dual-stack secondary receives address outside subnet", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v6-outside-pool"},
		{name: "dual-stack member address disagrees with inspect", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, fault: "v6-member-mismatch"},
		{name: "dual-stack IPv6 becomes dynamic at the same address", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, static: true, fault: "v6-static-to-dynamic"},
		{name: "dual-stack secondary grant required", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, dualStack: true, grantNetworks: []string{"frontend"}},
		{name: "none uses container grant", mode: "none", attachments: map[string][]string{"none": nil}, hostname: "offline-app"},
		{name: "builtin bridge uses container grant", mode: "bridge", attachments: map[string][]string{"bridge": nil}, hostname: "bridge-app"},
		{name: "default mode uses container grant", mode: "default", attachments: map[string][]string{"bridge": nil}, hostname: "default-app"},
		{name: "user bridge", mode: "backend", attachments: map[string][]string{"backend": {"db", "database"}}, hostname: "my-db"},
		{name: "default and user bridge", mode: "default", attachments: map[string][]string{"bridge": nil, "backend": {"db"}}},
		{name: "default primary read back as bridge", mode: "default", createdMode: "bridge", attachments: map[string][]string{"bridge": nil, "backend": {"db"}}},
		{name: "full network ID read back as name", mode: strings.Repeat("3", 64), createdMode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}},
		{name: "secondary reported as primary", mode: "frontend", createdMode: "backend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, fault: "wrong-primary"},
		{name: "two user bridges", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db", "database"}}},
		{name: "static address and MAC", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, static: true},
		{name: "MAC conflict after approval", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, static: true, fault: "ownership-conflict"},
		{name: "exited stays stopped", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, initialState: "exited"},
		{name: "created stays stopped", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, initialState: "created"},
		{name: "canceled after staging", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "cancel-after-create"},
		{name: "rollback rename response lost", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "rollback-lost-rename"},
		{name: "container grant alone", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, grantNetworks: []string{}},
		{name: "secondary network grant missing", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, grantNetworks: []string{"frontend"}},
		{name: "unrelated network grant", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, grantNetworks: []string{"frontend"}},
		{name: "network replaced after approval", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "replaced-network"},
		{name: "fixed MAC appears after approval", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "fixed-mac"},
		{name: "old removal rejected", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "remove-rejected"},
		{name: "old removal response lost", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "remove-lost-response"},
		{name: "alias lost at create", mode: "backend", attachments: map[string][]string{"backend": {"db"}}, fault: "alias-at-create"},
		{name: "alias lost on start", mode: "frontend", attachments: map[string][]string{"frontend": {"web"}, "backend": {"db"}}, fault: "alias-at-start"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &imageNetworkEngine{t: t, ipv6Enabled: tt.dualStack || tt.ipv6Only, ipv6Only: tt.ipv6Only, createdMode: tt.createdMode, networks: map[string]string{"frontend": strings.Repeat("3", 64), "backend": strings.Repeat("4", 64), "bridge": strings.Repeat("5", 64), "none": strings.Repeat("9", 64)},
				rows: map[string]*imageNetworkRow{}, original: strings.Repeat("1", 64), candidate: strings.Repeat("2", 64),
				localImage: "sha256:" + strings.Repeat("a", 64), newImage: "sha256:" + strings.Repeat("b", 64), fault: tt.fault}
			old := &imageNetworkRow{id: f.original, name: "demo", mode: tt.mode, state: "running", image: f.localImage,
				labels: map[string]string{"net.unraid.docker.managed": "dockerman"}, networks: map[string]imageNetworkEndpoint{}}
			if tt.initialState != "" {
				old.state = tt.initialState
			}
			if tt.fault == "v6-sysctl" {
				old.sysctls = map[string]string{"net.ipv6.conf.lo.disable_ipv6": "1"}
			}
			if tt.fault == "outside-at-rename" || tt.fault == "outside-on-candidate" {
				old.writableLayer = "original application data"
			}
			old.hostname = tt.hostname
			if old.hostname == "" {
				old.hostname = old.id[:12]
			}
			for name, aliases := range tt.attachments {
				priority := 0
				if name == "backend" {
					priority = 3
				}
				ep := imageNetworkEndpoint{NetworkID: f.networks[name], Aliases: slices.Clone(aliases), GwPriority: priority}
				if tt.static {
					ep.IPAMConfig = &imageTestIPAM{IPv4Address: imageTestSubnets[name] + "55"}
					ep.MacAddress = "02:42:aa:bb:cc:55"
					if tt.ipv6Only {
						ep.IPAMConfig.IPv4Address = ""
					}
					if f.ipv6Enabled {
						ep.IPAMConfig.IPv6Address = imageTestIPv6[name] + "55"
					}
				}
				old.networks[name] = ep
			}
			f.rows[old.id] = old
			d := fixtureDocker(t, f.request)
			f.storeDir = d.localPath("/var/lib/docker/containers")
			f.persist(old)
			path, err := d.templateFile(old.name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			const template = "<Container><Name>demo</Name><Repository>busybox:latest</Repository><Network>none</Network></Container>"
			if err := os.WriteFile(path, []byte(template), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.cancel = cancel
			initialState := old.state
			version, err := d.DeploymentVersion(ctx, imageNetworkAction, old.id)
			if tt.rejectPlan {
				if err == nil || version != "" || f.writeRequests != 0 || old.state != initialState {
					t.Fatalf("unexpected preflight result: version %q err=%v writes=%d state=%s", version, err, f.writeRequests, old.state)
				}
				return
			}
			if err != nil || version == "" {
				t.Fatalf("plan image update: version %q, error %v", version, err)
			}
			switch tt.fault {
			case "replaced-network":
				f.networks["backend"] = strings.Repeat("6", 64)
			case "ownership-conflict", "v6-ownership-conflict":
				f.conflict = true
			case "v6-static-to-dynamic":
				old.networks["backend"].IPAMConfig.IPv6Address = ""
				f.persist(old)
			case "fixed-mac":
				ep := old.networks["backend"]
				ep.MacAddress = "02:42:ac:11:00:02"
				old.networks["backend"] = ep
				f.persist(old)
			}
			grantNetworks := slices.Clone(tt.grantNetworks)
			if tt.grantNetworks == nil {
				for name := range tt.attachments {
					switch name {
					case "bridge", "default", "none":
					default:
						grantNetworks = append(grantNetworks, name)
					}
				}
			}
			slices.Sort(grantNetworks)
			keys := []string{old.id}
			for _, name := range grantNetworks {
				keys = append(keys, "network:"+name)
			}
			result, err := d.Deploy(WithGrant(ctx, imageNetworkAction, keys), imageNetworkAction, old.id, false, version)
			if tt.grantNetworks != nil {
				if !errors.Is(err, ErrNotApplied) || result.Ref != "" || f.writeRequests != 0 || len(f.rows) != 1 || f.rows[old.id] != old || old.name != "demo" || old.state != "running" {
					t.Fatalf("insufficient grant %v: ref=%q err=%v engine writes=%d original=%+v", keys, result.Ref, err, f.writeRequests, old)
				}
				return
			}
			var survivor *imageNetworkRow
			switch tt.fault {
			case "replaced-network", "fixed-mac", "ownership-conflict", "v6-ownership-conflict", "v6-static-to-dynamic":
				if !errors.Is(err, ErrNotApplied) || f.pulls != 0 || f.creates != 0 || f.stops != 0 {
					t.Fatalf("network changed before dispatch: err=%v pulls=%d creates=%d stops=%d", err, f.pulls, f.creates, f.stops)
				}
				survivor = f.rows[old.id]
			case "outside-on-candidate":
				candidate := f.rows[f.candidate]
				if err == nil || result.Ref != "" || len(f.rows) != 2 || f.rows[old.id] != old || candidate == nil || candidate.state != "running" ||
					candidate.networks["outside"].NetworkID != strings.Repeat("7", 64) || !slices.Equal(candidate.networks["outside"].Aliases, []string{"external"}) ||
					old.writableLayer != "original application data" || candidate.image != f.newImage || old.name == candidate.name {
					t.Fatalf("missing recovery state: err=%v ref=%q original=%+v candidate=%+v", err, result.Ref, old, candidate)
				}
				return
			case "outside-at-rename":
				survivor = f.rows[old.id]
				if err == nil || result.Ref != "" || survivor != old || f.creates != 1 || f.stops != 1 || f.starts != 0 ||
					survivor.writableLayer != "original application data" || survivor.networks["outside"].NetworkID != strings.Repeat("7", 64) ||
					!slices.Equal(survivor.networks["outside"].Aliases, []string{"external"}) {
					t.Fatalf("unsafe recovery after external attachment: err=%v result=%q creates=%d stops=%d restarts=%d survivor=%+v", err, result.Ref, f.creates, f.stops, f.starts, survivor)
				}
			case "v6-stopped-cutover-conflict":
				if !f.conflict || err == nil || result.Ref != "" || f.creates != 1 {
					t.Fatalf("late conflict: injected=%t err=%v ref=%q creates=%d", f.conflict, err, result.Ref, f.creates)
				}
				survivor = f.rows[old.id]
			case "alias-at-create", "cancel-after-create", "wrong-primary":
				if err == nil || f.creates != 1 || f.stops != 0 || f.starts != 0 {
					t.Fatalf("discard staged container: err=%v creates=%d stops=%d restarts=%d", err, f.creates, f.stops, f.starts)
				}
				survivor = f.rows[old.id]
			case "alias-at-start", "remove-rejected", "rollback-lost-rename", "v6-start-rejected", "v6-lost", "v6-wrong-prefix", "v6-member-mismatch", "v6-outside-pool", "v4-lost", "v4-wrong-prefix", "v4-member-mismatch":
				if err == nil || f.creates != 1 || f.stops != 1 || f.starts != 1 || f.candidateStarts != 1 {
					t.Fatalf("rollback after cutover failure: err=%v creates=%d stops=%d restarts=%d", err, f.creates, f.stops, f.starts)
				}
				survivor = f.rows[old.id]
			default:
				survivor = f.rows[result.Ref]
				if err != nil || result.Ref != f.candidate || survivor == nil || survivor.image != f.newImage {
					t.Fatalf("image update: ref=%q error=%v containers=%v", result.Ref, err, f.rows)
				}
			}
			wantState := "running"
			wantNetworkCount := len(tt.attachments)
			if tt.fault == "outside-at-rename" {
				wantState = "exited"
				wantNetworkCount++
			}
			if tt.initialState != "" {
				wantState = "created"
				if tt.fault == "v6-stopped-cutover-conflict" {
					wantState = tt.initialState
				}
				if f.stops != 0 || f.starts != 0 || f.candidateStarts != 0 {
					t.Fatal("stopped container experienced a stop/start during replacement")
				}
			}
			wantMode := tt.mode
			if survivor != nil && survivor.id == f.candidate && tt.createdMode != "" {
				wantMode = tt.createdMode
			}
			if len(f.rows) != 1 || survivor == nil || survivor.name != "demo" || survivor.state != wantState || survivor.mode != wantMode || len(survivor.networks) != wantNetworkCount {
				t.Fatalf("unexpected survivors: %v, selected %+v", f.rows, survivor)
			}
			hostname := tt.hostname
			if hostname == "" {
				hostname = survivor.id[:12]
			}
			if survivor.hostname != hostname {
				t.Fatalf("hostname=%q, want %q", survivor.hostname, hostname)
			}
			for name, aliases := range tt.attachments {
				actual := survivor.networks[name]
				got, want := slices.Clone(actual.Aliases), slices.Clone(aliases)
				slices.Sort(got)
				slices.Sort(want)
				expected := old.networks[name]
				if actual.NetworkID != expected.NetworkID || actual.GwPriority != expected.GwPriority || actual.MacAddress != expected.MacAddress || !reflect.DeepEqual(actual.IPAMConfig, expected.IPAMConfig) || !slices.Equal(got, want) {
					t.Errorf("%s network: got %+v, expected %+v", name, actual, old.networks[name])
				}
			}
		})
	}
}
