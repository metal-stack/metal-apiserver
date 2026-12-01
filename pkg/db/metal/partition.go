package metal

// A Partition represents a location.
type Partition struct {
	Base
	BootConfiguration  BootConfiguration `json:"bootconfig"`
	MgmtServiceAddress string            `json:"mgmtserviceaddr"`
	Labels             map[string]string `json:"labels"`
	DNSServers         DNSServers        `json:"dns_servers"`
	NTPServers         NTPServers        `json:"ntp_servers"`
}

// BootConfiguration defines the metal-hammer initrd, kernel and commandline
type BootConfiguration struct {
	ImageURL    string `json:"imageurl"`
	KernelURL   string `json:"kernelurl"`
	CommandLine string `json:"commandline"`
}

// PartitionsByID creates an indexed map of partitions where the id is the index.
func PartitionsByID(partitions []*Partition) map[string]*Partition {
	res := make(map[string]*Partition)
	for i, s := range partitions {
		res[s.ID] = partitions[i]
	}
	return res
}
