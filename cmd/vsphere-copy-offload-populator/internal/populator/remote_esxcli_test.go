package populator

import (
	"context"
	"errors"
	"fmt"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/cli/esx"
	"github.com/vmware/govmomi/object"
	"go.uber.org/mock/gomock"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/version"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
)

func TestRemoteEsxcli(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Remote ESXCLI Suite")
}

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
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, nil)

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
				mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, nil),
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
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, nil).Times(1)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, errors.New("rescan failed")).Times(2)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(rescanCmd)).Return(nil, nil).Times(1)

			err := rescan(context.Background(), mockClient, host, targetLUN)
			Expect(err).ToNot(HaveOccurred())
		})
		It("should retry even when scan fails and eventually succeed if device found", func() {
			listCmd := []string{"storage", "core", "device", "list", "-d", targetLUN}
			rescanCmd := []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}

			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, errors.New("device not found")).Times(3)
			mockClient.EXPECT().RunEsxCommand(gomock.Any(), host, gomock.Eq(listCmd)).Return(nil, nil).Times(1)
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

	Context("when authorized_keys falls back to SSH_OK", func() {
		It("should blame authorized_keys, not an old Python script", func() {
			client.executeResponse = "SSH_OK"

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.3", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(errors.Is(err, errAuthorizedKeysMisconfigured)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("datastore test-datastore"))
			Expect(err.Error()).To(ContainSubstring("over-escaping"))
			Expect(err.Error()).NotTo(ContainSubstring("old script format"))
			Expect(err.Error()).NotTo(ContainSubstring("Python-based"))
		})

		It("should treat empty output the same way", func() {
			client.executeResponse = ""

			err := checkScriptVersion(context.Background(), client, datastore, "0.3.3", publicKey)
			Expect(err).To(HaveOccurred())
			Expect(errors.Is(err, errAuthorizedKeysMisconfigured)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("datastore test-datastore"))
			Expect(err.Error()).NotTo(ContainSubstring("old script format"))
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
