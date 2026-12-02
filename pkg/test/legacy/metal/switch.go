package metal

import "time"

type (
	Switch struct {
		Base
		Rack               string            `rethinkdb:"rackid"`
		Room               string            `rethinkdb:"roomid"`
		Partition          string            `rethinkdb:"partitionid"`
		ReplaceMode        SwitchReplaceMode `rethinkdb:"mode"`
		ManagementIP       string            `rethinkdb:"management_ip"`
		ManagementUser     string            `rethinkdb:"management_user"`
		ConsoleCommand     string            `rethinkdb:"console_command"`
		OS                 *SwitchOS         `rethinkdb:"os"`
		Nics               Nics              `rethinkdb:"network_interfaces"`
		MachineConnections ConnectionMap     `rethinkdb:"machineconnections"`
	}

	SwitchStatus struct {
		Base
		LastSync      *SwitchSync `rethinkdb:"last_sync"`
		LastSyncError *SwitchSync `rethinkdb:"last_sync_error"`
	}

	SwitchBGPPortState struct {
		// FIXME add rethinkdb annotations, check against existing database entries
		Neighbor              string
		PeerGroup             string
		VrfName               string
		BgpState              BGPState
		BgpTimerUpEstablished uint64
		SentPrefixCounter     uint64
		AcceptedPrefixCounter uint64
	}

	SwitchSync struct {
		Time     time.Time     `rethinkdb:"time"`
		Duration time.Duration `rethinkdb:"duration"`
		Error    *string       `rethinkdb:"error"`
	}

	Connection struct {
		Nic       Nic    `rethinkdb:"nic"`
		MachineID string `rethinkdb:"machineid"`
	}
	Connections []Connection

	// ConnectionMap maps machine ids to connections
	ConnectionMap map[string]Connections

	SwitchOS struct {
		Vendor           SwitchOSVendor `rethinkdb:"vendor"`
		Version          string         `rethinkdb:"version"`
		MetalCoreVersion string         `rethinkdb:"metal_core_version"`
	}

	SwitchReplaceMode string
	SwitchOSVendor    string
)
