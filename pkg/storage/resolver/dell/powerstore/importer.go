package powerstore

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"github.com/vmware/govmomi/vim25/types"
)

// PowerstoreImporter implements CsiImportPlugin for Dell PowerStore via its REST API.
// Mirrors xcopy's PowerstoreClonner naming and credential-in-struct pattern.
type PowerstoreImporter struct {
	baseURL string // e.g. "https://10.0.0.1"
	user    string
	pass    string
	client  *http.Client
}

func NewPowerstoreImporter(host, user, pass string, skipSSL bool) (*PowerstoreImporter, error) {
	host = resolver.EnsureScheme(host)
	parsedURL, err := url.Parse(host)
	if err != nil || parsedURL.Scheme == "" || parsedURL.Host == "" {
		return nil, fmt.Errorf("STORAGE_HOSTNAME must be a full URL with scheme (e.g. https://host), got %q", host)
	}
	if parsedURL.Scheme != "https" {
		return nil, fmt.Errorf("STORAGE_HOSTNAME must use https, got %q", host)
	}

	return &PowerstoreImporter{
		baseURL: strings.TrimRight(host, "/"),
		user:    user,
		pass:    pass,
		client: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: skipSSL}, //nolint:gosec
			},
		},
	}, nil
}

// annotationKey is the PVC annotation the Dell CSI PowerStore driver reads to import a
// source volume (ER-K8S-BR47246-001). Provisional until confirmed with the MTV team.
const annotationKey = "import.storage.dell.com/volumeName"

// Resolve returns the PVC annotations the Dell CSI PowerStore driver needs to import the source array volume.
// It returns (nil, nil) for VVol and virtual-mode RDMs without snapshots so the disk falls through to other
// migration paths. Other disk types are rejected.
func (p *PowerstoreImporter) Resolve(backing *resolver.DiskBacking) (map[string]string, error) {
	if backing == nil {
		return nil, fmt.Errorf("nil disk backing")
	}
	switch resolver.DetectDiskType(backing) {
	case resolver.DiskTypeVVol:
		return nil, nil //nolint:nilnil
	case resolver.DiskTypeRDM:
		if backing.CompatibilityMode == string(types.VirtualDiskCompatibilityModeVirtualMode) {
			if backing.VMHasSnapshots {
				return nil, fmt.Errorf("PowerStore CSI import does not support virtual-mode RDMs with snapshots")
			}
			return nil, nil //nolint:nilnil
		}
		device := backing.DeviceName
		if device == "" {
			device = backing.LunUuid
		}
		return p.resolveRDM(device)
	default:
		return nil, fmt.Errorf("PowerStore CSI import does not support VMDK disks")
	}
}

// resolveRDM maps a vSphere RDM device name to a PowerStore volume name via its WWN.
// DeviceName can be "naa.<hex>", VML format "vml.<hex>" (optionally as a full
// "/vmfs/devices/disks/..." path) or a bare NAA. For VML, the WWN is embedded at hex
// positions 10–42 (NAA type 6 = IEEE Registered Extended). PowerStore volumes store the
// WWN with the "naa." prefix, so the extracted value keeps it.
func (p *PowerstoreImporter) resolveRDM(deviceName string) (map[string]string, error) {
	wwn, err := extractWWN(deviceName)
	if err != nil {
		return nil, fmt.Errorf("PowerStore RDM resolution failed (DeviceName: %s): %w", deviceName, err)
	}
	name, err := p.volumeNameByField("wwn", wwn)
	if err != nil {
		return nil, fmt.Errorf("PowerStore RDM resolution failed (DeviceName: %s): %w", deviceName, err)
	}
	return map[string]string{annotationKey: name}, nil
}

// extractWWN returns the lowercase, "naa."-prefixed PowerStore WWN from a NAA, VML or
// bare-NAA vSphere device name, which may be given as a full device path.
func extractWWN(deviceName string) (string, error) {
	lower := strings.ToLower(strings.TrimSpace(deviceName))
	if i := strings.LastIndex(lower, "naa."); i >= 0 {
		return lower[i:], nil
	}
	if i := strings.LastIndex(lower, "vml."); i >= 0 {
		naa, err := resolver.NAAFromVML(lower[i:])
		if err != nil {
			return "", err
		}
		return "naa." + naa, nil
	}
	if len(lower) == 32 && strings.HasPrefix(lower, "6") {
		return "naa." + lower, nil
	}
	return "", fmt.Errorf("unrecognized RDM device name %q: expected naa.<hex> or vml.<hex>", deviceName)
}

// volumeNameByField queries GET /api/rest/volume?<field>=eq.<value>&select=name and
// returns the matching volume's name.
func (p *PowerstoreImporter) volumeNameByField(field, value string) (string, error) {
	queryURL := fmt.Sprintf("%s/api/rest/volume?select=name&%s=eq.%s", p.baseURL, field, url.QueryEscape(value))
	req, err := http.NewRequest(http.MethodGet, queryURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to build PowerStore request: %w", err)
	}
	req.SetBasicAuth(p.user, p.pass)

	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("PowerStore volumes request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read PowerStore response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("PowerStore API returned %d: %s", resp.StatusCode, string(body))
	}

	var volumes []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &volumes); err != nil {
		return "", fmt.Errorf("failed to parse PowerStore response: %w", err)
	}
	if len(volumes) != 1 {
		return "", fmt.Errorf("expected 1 PowerStore volume for %s=%s, found %d", field, value, len(volumes))
	}
	return volumes[0].Name, nil
}
