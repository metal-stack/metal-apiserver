package metal

// A Partition represents a location.
type Partition struct {
	Base
	BootConfiguration  BootConfiguration `rethinkdb:"bootconfig"`
	MgmtServiceAddress string            `rethinkdb:"mgmtserviceaddr"`
	Labels             map[string]string `rethinkdb:"labels"`
	DNSServers         DNSServers        `rethinkdb:"dns_servers"`
	NTPServers         NTPServers        `rethinkdb:"ntp_servers"`
}

// BootConfiguration defines the metal-hammer initrd, kernel and commandline
type BootConfiguration struct {
	ImageURL    string `rethinkdb:"imageurl"`
	KernelURL   string `rethinkdb:"kernelurl"`
	CommandLine string `rethinkdb:"commandline"`
}
