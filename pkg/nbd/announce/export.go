package announce

// Export describes a ready read-only NBD export in the /disks response.
type Export struct {
	WWID   string `json:"wwid"`
	Port   int    `json:"port"`
	Device string `json:"device"`
	Size   uint64 `json:"size,omitempty"`
}
