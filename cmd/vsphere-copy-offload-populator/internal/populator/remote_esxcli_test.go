package populator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/cli/esx"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
	"go.uber.org/mock/gomock"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/version"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
)

func TestRemoteEsxcli(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Remote ESXCLI Suite")
}

var foundDevice = []esx.Values{{"Status": {"on"}}}

var _ = Describe("rescan", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *vmware_mocks.MockClient
		host       *object.HostSystem
		targetLUN  string
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = vmware_mocks.NewMockClient(ctrl)
		host = &object.HostSystem{} // A dummy host system
		targetLUN = "naa.1234567890"
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	Context("when the device is found on the first attempt", func() {
		It("should return nil", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(foundDevice, nil)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("when the device is found after a rescan", func() {
		It("should return nil", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			rescanCmd := []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}

			gomock.InOrder(
				mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, errors.New("device not found")),
				mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, nil),
				mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(foundDevice, nil),
			)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("when the device is never found", func() {
		It("should return an error", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			rescanCmd := []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}

			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, errors.New("device not found")).Times(rescanRetries + 1)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, nil).Times(rescanRetries)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to find device"))
		})
	})

	Context("when rescan command always fails", func() {
		It("should retry and eventually fail if device not found", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			rescanCmd := []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}

			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, errors.New("device not found")).Times(rescanRetries + 1)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, errors.New("rescan failed")).Times(rescanRetries)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to find device"))
		})
	})

	Context("when rescan command fails", func() {
		It("should retry and eventually succeed if device found", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			rescanCmd := []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}

			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, errors.New("device not found")).Times(3)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(foundDevice, nil).Times(1)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, errors.New("rescan failed")).Times(2)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, nil).Times(1)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).ToNot(HaveOccurred())
		})
		It("should retry even when scan fails and eventually succeed if device found", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			rescanCmd := []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}

			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, errors.New("device not found")).Times(3)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(foundDevice, nil).Times(1)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, errors.New("rescan failed")).Times(3)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

// stubSSHClient is a test implementation of SSHClient for testing checkScriptVersion
type stubSSHClient struct {
	executeResponse string
	executeError    error
}

func (s *stubSSHClient) Connect(ctx context.Context, hostname, username string, privateKey []byte) error {
	return nil
}

func (s *stubSSHClient) ExecuteCommand(_ context.Context, datastore, sshCommand string, args ...string) (string, error) {
	return s.executeResponse, s.executeError
}

func (s *stubSSHClient) Close() error {
	return nil
}

var _ = Describe("checkScriptVersion", func() {
	var (
		client    *stubSSHClient
		datastore string
		publicKey []byte
	)

	BeforeEach(func() {
		client = &stubSSHClient{}
		datastore = "test-datastore"
		publicKey = []byte("ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ... test@example.com")
	})

	Context("when script version matches embedded version", func() {
		It("should succeed", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>{"version": "0.3.1"}</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when script version is newer than embedded version", func() {
		It("should succeed", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>{"version": "0.4.0"}</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when script version is older than embedded version", func() {
		It("should return error indicating old SSH key format", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>{"version": "0.2.0"}</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("version mismatch"))
			Expect(err.Error()).To(ContainSubstring("uploaded 0.3.1, but SSH returned 0.2.0"))
			Expect(err.Error()).To(ContainSubstring("old SSH key format detected"))
		})
	})

	Context("when ExecuteCommand fails", func() {
		It("should return error indicating old script format", func() {
			client.executeError = fmt.Errorf("command failed: file not found")

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("old script format detected"))
			Expect(err.Error()).To(ContainSubstring("Python-based"))
		})
	})

	Context("when XML response is invalid", func() {
		It("should return parsing error", func() {
			client.executeResponse = "not valid XML"

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to parse version response"))
		})
	})

	Context("when status is non-zero", func() {
		It("should return error", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>1</string></field>
        <field name="message"><string>command failed</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("version command failed"))
		})
	})

	Context("when JSON in message is invalid", func() {
		It("should return JSON parsing error", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>not valid json</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to parse version JSON"))
		})
	})

	Context("version comparison edge cases", func() {
		DescribeTable("version comparisons",
			func(scriptVersion, embeddedVersion string, shouldSucceed bool) {
				client.executeResponse = fmt.Sprintf(`<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>{"version": "%s"}</string></field>
    </structure>
</output>`, scriptVersion)

				err := checkScriptVersion(context.Background(), client, datastore, embeddedVersion, publicKey)
				if shouldSucceed {
					Expect(err).ToNot(HaveOccurred(), "Expected version %s >= %s to succeed", scriptVersion, embeddedVersion)
				} else {
					Expect(err).To(HaveOccurred(), "Expected version %s < %s to fail", scriptVersion, embeddedVersion)
				}
			},
			Entry("1.0 vs 1.0.0 should be equal", "1.0", "1.0.0", true),
			Entry("2.0.0 vs 1.9.9 - script is newer", "2.0.0", "1.9.9", true),
			Entry("1.9.9 vs 2.0.0 - script is older", "1.9.9", "2.0.0", false),
			Entry("0.10.0 vs 0.9.0 - script is newer", "0.10.0", "0.9.0", true),
			Entry("0.3.1 vs 0.3.1 - exact match", "0.3.1", "0.3.1", true),
		)
	})

	Context("when version format is invalid", func() {
		It("should return error for invalid script version", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>{"version": "not-a-version"}</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.1", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid script version format"))
		})

		It("should return error for invalid embedded version", func() {
			client.executeResponse = `<?xml version="1.0" ?>
<output xmlns="http://www.vmware.com/Products/ESX/5.0/esxcli/">
    <structure typeName="result">
        <field name="status"><string>0</string></field>
        <field name="message"><string>{"version": "0.3.1"}</string></field>
    </structure>
</output>`

			err := checkScriptVersion(context.Background(), client, datastore, "invalid-version", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid embedded version format"))
		})
	})
})

var _ = Describe("validateVibVersion", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *vmware_mocks.MockClient
		host       *object.HostSystem
		origVibVer string
	)

	versionCmd := []string{"vmkfstools", "version"}

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = vmware_mocks.NewMockClient(ctrl)
		host = &object.HostSystem{}
		origVibVer = version.VibVersion
		version.VibVersion = "0.3.3"
	})

	AfterEach(func() {
		version.VibVersion = origVibVer
		ctrl.Finish()
	})

	Context("when VIB version matches required version", func() {
		It("should succeed", func() {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(versionCmd)).
				Return([]esx.Values{{"message": {fmt.Sprintf(`{"version": "%s"}`, version.VibVersion)}}}, nil)

			_, err := validateVibVersion(context.Background(), mockClient, host)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when VIB version is newer than required", func() {
		It("should succeed", func() {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(versionCmd)).
				Return([]esx.Values{{"message": {`{"version": "0.5.0"}`}}}, nil)

			_, err := validateVibVersion(context.Background(), mockClient, host)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when VIB version is older than required", func() {
		It("should warn and proceed without error", func() {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(versionCmd)).
				Return([]esx.Values{{"message": {`{"version": "0.1.0"}`}}}, nil)

			_, err := validateVibVersion(context.Background(), mockClient, host)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when VIB is not installed (command fails)", func() {
		It("should succeed (skip validation for backward compatibility)", func() {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(versionCmd)).
				Return(nil, errors.New("method 'version' not found in name space 'vmkfstools'"))

			_, err := validateVibVersion(context.Background(), mockClient, host)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when version response contains invalid JSON", func() {
		It("should succeed (skip validation for backward compatibility)", func() {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(versionCmd)).
				Return([]esx.Values{{"message": {"not-json"}}}, nil)

			_, err := validateVibVersion(context.Background(), mockClient, host)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("when version string is not valid semver", func() {
		It("should succeed (skip validation for backward compatibility)", func() {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(versionCmd)).
				Return([]esx.Values{{"message": {`{"version": "not-a-version"}`}}}, nil)

			_, err := validateVibVersion(context.Background(), mockClient, host)
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

// fakeESX answers esxcli commands and tracks the device state.
type fakeESX struct {
	mu       sync.Mutex
	status   string
	statuses []string // consumed one per device list call; the last value repeats
	calls    []string
	onList   func() ([]esx.Values, error)
}

func (f *fakeESX) run(_ context.Context, _ *object.HostSystem, cmd []string) ([]esx.Values, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	joined := strings.Join(cmd, " ")
	f.calls = append(f.calls, joined)
	switch {
	case strings.HasPrefix(joined, "storage core device list"):
		if f.onList != nil {
			return f.onList()
		}
		if len(f.statuses) > 0 {
			f.status = f.statuses[0]
			if len(f.statuses) > 1 {
				f.statuses = f.statuses[1:]
			}
		}
		return []esx.Values{{"Status": {f.status}}}, nil
	case strings.Contains(joined, "--state off"):
		f.status = "off"
	case strings.Contains(joined, "--state on"):
		f.status = "on"
	case joined == "vmkfstools version":
		return nil, errors.New("unsupported")
	case strings.HasPrefix(joined, "vmkfstools clone"):
		return []esx.Values{{"message": {`{"taskId":"t1"}`}}}, nil
	case strings.HasPrefix(joined, "vmkfstools taskGet"):
		return []esx.Values{{"message": {`{"taskId":"t1","exitCode":"0"}`}}}, nil
	}
	return nil, nil
}

func (f *fakeESX) count(cmd string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == cmd {
			n++
		}
	}
	return n
}

// emptyThen returns an empty device list on the first call, then a row with the given status.
func emptyThen(status string) func() ([]esx.Values, error) {
	calls := 0
	return func() ([]esx.Values, error) {
		calls++
		if calls == 1 {
			return []esx.Values{}, nil
		}
		return []esx.Values{{"Status": {status}}}, nil
	}
}

var _ = Describe("rescan device status", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *vmware_mocks.MockClient
		host       *object.HostSystem
		naa        = "naa.1234567890"
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = vmware_mocks.NewMockClient(ctrl)
		host = &object.HostSystem{}
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	DescribeTable("rescan",
		func(fake *fakeESX, wantErr string, wantOnCalls int) {
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Any()).DoAndReturn(fake.run).AnyTimes()

			err := rescan(context.Background(), mockClient, host, naa)

			if wantErr == "" {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring(wantErr)))
			}
			Expect(fake.count("storage core device set --state on -d " + naa)).To(Equal(wantOnCalls))
		},
		Entry("always-empty list is not found and does not panic",
			&fakeESX{onList: func() ([]esx.Values, error) { return []esx.Values{}, nil }}, "not found", 0),
		Entry("empty list then device on succeeds",
			&fakeESX{onList: emptyThen("on")}, "", 0),
		Entry("device off then on succeeds after one re-enable",
			&fakeESX{statuses: []string{"off", "on"}}, "", 1),
		Entry("device dead timeout then on succeeds after one re-enable",
			&fakeESX{statuses: []string{"dead timeout", "on"}}, "", 1),
		Entry("device that stays off is not reported as found",
			&fakeESX{statuses: []string{"off"}}, "not usable", rescanRetries),
	)
})

var _ = Describe("rescan off device recovery", func() {
	It("removes from detached list, re-enables, then rescans the adapter", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := vmware_mocks.NewMockClient(ctrl)
		host := &object.HostSystem{}
		naa := "naa.1"
		fake := &fakeESX{statuses: []string{"off", "on"}}
		mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Any()).DoAndReturn(fake.run).AnyTimes()

		Expect(rescan(context.Background(), mockClient, host, naa)).To(Succeed())

		Expect(fake.calls).To(Equal([]string{
			"storage core device list -d " + naa,
			"storage core device detached remove -d " + naa,
			"storage core device set --state on -d " + naa,
			"storage core adapter rescan -t add -a 1",
			"storage core device list -d " + naa,
		}))
	})
})

var _ = Describe("rescan empty device list", func() {
	It("rescans the adapter before accepting a device that was first missing", func() {
		ctrl := gomock.NewController(GinkgoT())
		defer ctrl.Finish()
		mockClient := vmware_mocks.NewMockClient(ctrl)
		host := &object.HostSystem{}
		fake := &fakeESX{onList: emptyThen("on")}
		mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Any()).DoAndReturn(fake.run).AnyTimes()

		Expect(rescan(context.Background(), mockClient, host, "naa.1")).To(Succeed())
		Expect(fake.count("storage core adapter rescan -t add -a 1")).To(Equal(1))
	})
})

type fakeLocker struct{}

func (fakeLocker) WithLock(ctx context.Context, _ string, work func(context.Context) error) error {
	return work(ctx)
}

type fakeStorage struct {
	mu          sync.Mutex
	lun         LUN
	groups      []string
	mapTargetFn func(LUN) (LUN, error)
	unmapped    []LUN
	restored    []string
}

func (f *fakeStorage) EnsureClonnerIgroup(string, []string) (MappingContext, error) {
	return MappingContext{}, nil
}
func (f *fakeStorage) ResolvePVToLUN(PersistentVolume) (LUN, error) { return f.lun, nil }
func (f *fakeStorage) CurrentMappedGroups(LUN, MappingContext) ([]string, error) {
	return f.groups, nil
}
func (f *fakeStorage) MapTarget(l LUN, _ MappingContext) (LUN, error) {
	if f.mapTargetFn != nil {
		return f.mapTargetFn(l)
	}
	return l, nil
}
func (f *fakeStorage) UnmapTarget(l LUN, _ MappingContext) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unmapped = append(f.unmapped, l)
	return nil
}
func (f *fakeStorage) Map(group string, l LUN, _ MappingContext) (LUN, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored = append(f.restored, group)
	return l, nil
}
func (f *fakeStorage) UnMap(string, LUN, MappingContext) error { return nil }

var _ = Describe("Populate cleanup", func() {
	var (
		ctrl       *gomock.Controller
		mockClient *vmware_mocks.MockClient
		host       *object.HostSystem
		fake       *fakeESX
		naa        = "naa.600abc"
	)

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		mockClient = vmware_mocks.NewMockClient(ctrl)
		host = &object.HostSystem{}
		fake = &fakeESX{status: "on"}
		mockClient.EXPECT().GetEsxById(gomock.Any(), "host-1").Return(host, nil)
		mockClient.EXPECT().GetDatastoreActiveAdapters(gomock.Any(), host, "ds1", gomock.Any()).
			Return([]vmware.HostAdapter{{Name: "vmhba1", Id: "fc.1"}}, nil)
		mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Any()).DoAndReturn(fake.run).AnyTimes()
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	populate := func(storage *fakeStorage) (error, error) {
		p := &RemoteEsxcliPopulator{VSphereClient: mockClient, StorageApi: storage}
		quit := make(chan error, 1)
		err := p.Populate(context.Background(), "vm-1", "host-1", "[ds1] vm/disk.vmdk",
			PersistentVolume{Name: "pv"}, fakeLocker{}, make(chan uint64, 16), make(chan int, 16), quit)
		return err, <-quit
	}

	It("restores each original mapping and succeeds", func() {
		storage := &fakeStorage{lun: LUN{Name: "vol1", NAA: naa}, groups: []string{"orig"}}

		err, quitErr := populate(storage)

		Expect(err).NotTo(HaveOccurred())
		Expect(quitErr).NotTo(HaveOccurred())
		Expect(storage.restored).To(Equal([]string{"orig"}))
	})

	It("still unmaps the resolved LUN when MapTarget fails", func() {
		storage := &fakeStorage{
			lun:         LUN{Name: "vol1", NAA: naa},
			mapTargetFn: func(LUN) (LUN, error) { return LUN{}, errors.New("map failed") },
		}

		err, quitErr := populate(storage)

		Expect(err).To(MatchError(ContainSubstring("failed to map lun")))
		Expect(quitErr).To(MatchError(ContainSubstring("failed to map lun")))
		Expect(storage.unmapped).To(HaveLen(1))
		Expect(storage.unmapped[0].Name).To(Equal("vol1"))
	})
})

var _ = Describe("getHostDC", func() {
	const parentResponse = `<?xml version="1.0" encoding="UTF-8"?>` +
		`<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<soapenv:Body><RetrievePropertiesExResponse xmlns="urn:vim25"><returnval><objects>` +
		`<obj type="HostSystem">host-1</obj><propSet><name>parent</name>` +
		`<val xsi:type="ManagedObjectReference" type="Folder">group-h4</val></propSet>` +
		`</objects></returnval></RetrievePropertiesExResponse></soapenv:Body></soapenv:Envelope>`

	// newHost builds a host whose property-collector calls are answered by handler.
	newHost := func(handler http.HandlerFunc) (*object.HostSystem, func()) {
		server := httptest.NewServer(handler)
		u, err := url.Parse(server.URL)
		Expect(err).NotTo(HaveOccurred())
		sc := soap.NewClient(u, true)
		client := &vim25.Client{
			Client:         sc,
			RoundTripper:   sc,
			ServiceContent: types.ServiceContent{PropertyCollector: types.ManagedObjectReference{Type: "PropertyCollector", Value: "pc"}},
		}
		return object.NewHostSystem(client, types.ManagedObjectReference{Type: "HostSystem", Value: "host-1"}), server.Close
	}

	It("returns an error instead of exiting when the host parent lookup fails", func() {
		host, closeServer := newHost(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		defer closeServer()

		dc, err := getHostDC(host)

		Expect(dc).To(BeNil())
		Expect(err).To(MatchError(ContainSubstring("failed to retrieve host parent")))
	})

	It("returns an error instead of exiting when the intermediate parent lookup fails", func() {
		requests := 0
		host, closeServer := newHost(func(w http.ResponseWriter, _ *http.Request) {
			requests++
			if requests == 1 {
				w.Header().Set("Content-Type", "text/xml")
				_, _ = w.Write([]byte(parentResponse))
				return
			}
			http.Error(w, "boom", http.StatusInternalServerError)
		})
		defer closeServer()

		dc, err := getHostDC(host)

		Expect(dc).To(BeNil())
		Expect(err).To(MatchError(ContainSubstring("failed to retrieve intermediate parent")))
		Expect(requests).To(Equal(2))
	})
})
