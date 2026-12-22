// Generated-by: Claude
package conversion

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/kubev2v/forklift/pkg/virt-v2v/config"
	"github.com/kubev2v/forklift/pkg/virt-v2v/errorreporting"
	"github.com/kubev2v/forklift/pkg/virt-v2v/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
)

func TestConversion(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Conversion test suite")
}

var _ = Describe("Conversion", func() {
	var conversion *Conversion
	var mockCtrl *gomock.Controller
	var mockCommandExecutor *utils.MockCommandExecutor
	var mockCommandBuilder *utils.MockCommandBuilder
	var mockFileSystem *utils.MockFileSystem
	var appConfig *config.AppConfig

	BeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		mockCommandExecutor = utils.NewMockCommandExecutor(mockCtrl)
		mockCommandBuilder = utils.NewMockCommandBuilder(mockCtrl)
		mockFileSystem = utils.NewMockFileSystem(mockCtrl)

		appConfig = &config.AppConfig{
			SupportsNoFstrim: true,
		}
		conversion = &Conversion{
			AppConfig:      appConfig,
			CommandBuilder: mockCommandBuilder,
			fileSystem:     mockFileSystem,
		}
	})

	Describe("writeTerminationFailure", func() {
		It("writes the canonical known failure payload", func() {
			output := "virt-v2v: error: filesystem was mounted read-only, even though we asked for it to be mounted read-write. " +
				"This usually means that the filesystem was not cleanly unmounted."
			failure := errorreporting.Classify(output)
			payload, err := errorreporting.Encode(failure)
			Expect(err).ToNot(HaveOccurred())

			mockFileSystem.EXPECT().WriteFile("/dev/termination-log", payload, os.FileMode(0644)).Return(nil)

			conversion.writeTerminationFailure([]byte(output), nil)
		})

		It("does not write a payload for an unknown failure", func() {
			conversion.writeTerminationFailure(nil, []byte("virt-v2v: error: unknown failure"))
		})
	})

	Describe("RunVirtV2v", func() {
		It("keeps the existing monitor path on success", func() {
			monitorInput := make(chan io.Reader, 1)

			appConfig.Source = config.OVA
			appConfig.DiskPath = "/path/to/disk.ova"

			mockCommandBuilder.EXPECT().New("virt-v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/path/to/disk.ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

			mockCommandBuilder.EXPECT().New("/usr/local/bin/virt-v2v-monitor").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().SetStdin(gomock.Any()).Do(func(input io.Reader) {
				monitorInput <- input
			})
			mockCommandExecutor.EXPECT().Start().DoAndReturn(func() error {
				go func() { _, _ = io.Copy(io.Discard, <-monitorInput) }()
				return nil
			})
			mockCommandExecutor.EXPECT().SetStdout(gomock.Any())
			mockCommandExecutor.EXPECT().SetStderr(gomock.Any())
			mockCommandExecutor.EXPECT().Run().Return(nil)
			mockCommandExecutor.EXPECT().Wait().Return(nil)

			conversion.AppConfig = appConfig
			Expect(conversion.RunVirtV2v(nil)).To(Succeed())
		})

		It("captures a known failure and writes its termination payload", func() {
			var stdout, stderr io.Writer
			monitorInput := make(chan io.Reader, 1)
			output := "virt-v2v: error: filesystem was mounted read-only, even though we asked for it to be mounted read-write. " +
				"This usually means that the filesystem was not cleanly unmounted."
			failure := errorreporting.Classify(output)
			payload, err := errorreporting.Encode(failure)
			Expect(err).ToNot(HaveOccurred())

			appConfig.Source = config.OVA
			appConfig.DiskPath = "/path/to/disk.ova"

			mockCommandBuilder.EXPECT().New("virt-v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/path/to/disk.ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

			mockCommandBuilder.EXPECT().New("/usr/local/bin/virt-v2v-monitor").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().SetStdin(gomock.Any()).Do(func(input io.Reader) {
				monitorInput <- input
			})
			mockCommandExecutor.EXPECT().Start().DoAndReturn(func() error {
				go func() { _, _ = io.Copy(io.Discard, <-monitorInput) }()
				return nil
			})
			mockCommandExecutor.EXPECT().SetStdout(gomock.Any()).Do(func(writer io.Writer) { stdout = writer })
			mockCommandExecutor.EXPECT().SetStderr(gomock.Any()).Do(func(writer io.Writer) { stderr = writer })
			mockCommandExecutor.EXPECT().Run().DoAndReturn(func() error {
				_, _ = stdout.Write([]byte("normal output"))
				_, _ = stderr.Write([]byte(output))
				return errors.New("conversion failed")
			})
			mockCommandExecutor.EXPECT().Wait().Return(nil)
			mockFileSystem.EXPECT().WriteFile("/dev/termination-log", payload, os.FileMode(0644)).Return(nil)

			conversion.AppConfig = appConfig
			err = conversion.RunVirtV2v(nil)
			Expect(err).To(MatchError("run virt-v2v: conversion failed"))
		})

		It("wraps a monitor failure with operation context", func() {
			monitorInput := make(chan io.Reader, 1)
			monitorErr := errors.New("monitor failed")

			appConfig.Source = config.OVA
			appConfig.DiskPath = "/path/to/disk.ova"

			mockCommandBuilder.EXPECT().New("virt-v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/path/to/disk.ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

			mockCommandBuilder.EXPECT().New("/usr/local/bin/virt-v2v-monitor").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().SetStdin(gomock.Any()).Do(func(input io.Reader) {
				monitorInput <- input
			})
			mockCommandExecutor.EXPECT().Start().DoAndReturn(func() error {
				go func() { _, _ = io.Copy(io.Discard, <-monitorInput) }()
				return nil
			})
			mockCommandExecutor.EXPECT().SetStdout(gomock.Any())
			mockCommandExecutor.EXPECT().SetStderr(gomock.Any())
			mockCommandExecutor.EXPECT().Run().Return(nil)
			mockCommandExecutor.EXPECT().Wait().Return(monitorErr)

			conversion.AppConfig = appConfig
			err := conversion.RunVirtV2v(nil)
			Expect(err).To(MatchError("wait for virt-v2v-monitor: monitor failed"))
			Expect(errors.Is(err, monitorErr)).To(BeTrue())
		})
	})

	Describe("RunVirtV2VInspection", func() {
		It("passes virt-v2v-inspection with multiple disks",
			func() {
				appConfig.InspectionOutputFile = config.InspectionOutputFile
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/new-vm-name-sda"},
					{Link: "/var/tmp/v2v/new-vm-name-sdb"},
				}

				mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/new-vm-name-sda").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/new-vm-name-sdb").Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run()

				err := conversion.RunVirtV2VInspection()
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("passes virt-v2v-inspection with inspector extra args",
			func() {
				appConfig.InspectionOutputFile = config.InspectionOutputFile
				appConfig.InspectorExtraArgs = []string{"--extra-arg1", "--extra-arg2"}
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/new-vm-name-sda"},
				}

				mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddExtraArgs("--extra-arg1", "--extra-arg2").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/new-vm-name-sda").Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run()

				err := conversion.RunVirtV2VInspection()
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("returns error when command fails",
			func() {
				appConfig.InspectionOutputFile = config.InspectionOutputFile
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/new-vm-name-sda"},
				}

				mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/new-vm-name-sda").Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run().Return(errors.New("command failed"))

				err := conversion.RunVirtV2VInspection()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(Equal("command failed"))
			},
		)
	})

	Describe("RunVirtV2vInPlace", func() {
		It("passes virt-v2v-in-place with libvirtxml",
			func() {
				appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain

				mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional(config.V2vInPlaceLibvirtDomain).Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run()

				err := conversion.RunVirtV2vInPlace(nil)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("places inline customize args before in-place domain", func() {
			dir, err := os.MkdirTemp("", "v2v-inline")
			Expect(err).NotTo(HaveOccurred())
			defer func() { _ = os.RemoveAll(dir) }()

			appConfig.Workdir = dir
			appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain

			var args []string
			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag(gomock.Any()).DoAndReturn(func(flag string) utils.CommandBuilder {
				args = append(args, flag)
				return mockCommandBuilder
			}).AnyTimes()
			mockCommandBuilder.EXPECT().AddArg(gomock.Any(), gomock.Any()).DoAndReturn(func(flag, value string) utils.CommandBuilder {
				args = append(args, flag, value)
				return mockCommandBuilder
			}).AnyTimes()
			mockCommandBuilder.EXPECT().AddPositional(gomock.Any()).DoAndReturn(func(value string) utils.CommandBuilder {
				args = append(args, value)
				return mockCommandBuilder
			}).AnyTimes()
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err = conversion.RunVirtV2vInPlace(&utils.InspectionOS{Osinfo: "rhel9"})
			Expect(err).NotTo(HaveOccurred())

			runIdx := -1
			domainIdx := -1
			for i, arg := range args {
				if arg == "--run" && runIdx < 0 {
					runIdx = i
				}
				if arg == config.V2vInPlaceLibvirtDomain {
					domainIdx = i
				}
			}
			Expect(runIdx).To(BeNumerically(">=", 0))
			Expect(domainIdx).To(BeNumerically(">", runIdx))
		})

		It("passes virt-v2v-in-place with extra args",
			func() {
				appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain
				appConfig.ExtraArgs = []string{"--debug", "--verbose"}

				mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddExtraArgs("--debug", "--verbose").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional(config.V2vInPlaceLibvirtDomain).Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run()

				err := conversion.RunVirtV2vInPlace(nil)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("returns error when command fails",
			func() {
				appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain

				mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional(config.V2vInPlaceLibvirtDomain).Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run().Return(errors.New("in-place conversion failed"))

				err := conversion.RunVirtV2vInPlace(nil)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(Equal("in-place conversion failed"))
			},
		)
	})

	Describe("RunVirtV2vInPlaceDisk", func() {
		It("runs virt-v2v-in-place with disk mode",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
					{Link: "/var/tmp/v2v/vm-sdb"},
				}

				mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sdb").Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run()

				err := conversion.RunVirtV2vInPlaceDisk(nil)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("returns error when no disks found",
			func() {
				conversion.Disks = []*Disk{}

				err := conversion.RunVirtV2vInPlaceDisk(nil)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(Equal("no disks found for in-place conversion"))
			},
		)

		It("runs virt-v2v-in-place disk mode with extra args",
			func() {
				appConfig.ExtraArgs = []string{"--custom-flag"}
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddExtraArgs("--custom-flag").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)

				mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

				mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
				mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
				mockCommandExecutor.EXPECT().Run()

				err := conversion.RunVirtV2vInPlaceDisk(nil)
				Expect(err).ToNot(HaveOccurred())
			},
		)
	})

	Describe("addCommonArgs", func() {
		It("adds common args with root disk and multiple static IPs",
			func() {
				appConfig := config.AppConfig{
					RootDisk:  "/dev/sda",
					StaticIPs: "00:11:22:33:44:55:ip:192.168.1.100_00:11:22:33:44:56:ip:192.168.1.101",
				}
				conversion.AppConfig = &appConfig

				mockCommandBuilder.EXPECT().AddArg("--root", "/dev/sda").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--mac", "00:11:22:33:44:55:ip:192.168.1.100").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--mac", "00:11:22:33:44:56:ip:192.168.1.101").Return(mockCommandBuilder)

				err := conversion.addCommonArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("adds common args with root disk and single static IP",
			func() {
				appConfig := config.AppConfig{
					RootDisk:  "/dev/sda",
					StaticIPs: "00:11:22:33:44:55:ip:192.168.1.100",
				}
				conversion.AppConfig = &appConfig
				mockCommandBuilder.EXPECT().AddArg("--root", "/dev/sda").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--mac", "00:11:22:33:44:55:ip:192.168.1.100").Return(mockCommandBuilder)

				err := conversion.addCommonArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("rewrites --mac keys when MacRemap is set",
			func() {
				appConfig := config.AppConfig{
					RootDisk:  "/dev/sda",
					StaticIPs: "00:50:56:b4:24:87:ip:10.0.0.1,10.0.0.254,24_00:50:56:b4:57:5d:ip:10.0.1.1,10.0.1.254,24",
					MacRemap:  "00:50:56:b4:24:87=7e:8b:27:d1:ea:36,00:50:56:b4:57:5d=c2:86:87:ad:12:b0",
				}
				conversion.AppConfig = &appConfig
				mockCommandBuilder.EXPECT().AddArg("--root", "/dev/sda").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--mac", "7e:8b:27:d1:ea:36:ip:10.0.0.1,10.0.0.254,24").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--mac", "c2:86:87:ad:12:b0:ip:10.0.1.1,10.0.1.254,24").Return(mockCommandBuilder)

				err := conversion.addCommonArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("adds common args with root disk as default",
			func() {
				appConfig := config.AppConfig{}
				conversion = &Conversion{
					AppConfig:      &appConfig,
					CommandBuilder: mockCommandBuilder,
				}
				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)

				err := conversion.addCommonArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("adds clevis key when NbdeClevis is true",
			func() {
				appConfig := config.AppConfig{
					NbdeClevis: true,
				}
				conversion.AppConfig = &appConfig

				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArgs("--key", "all:clevis").Return(mockCommandBuilder)

				err := conversion.addCommonArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("adds LUKS keys when Luksdir is set and files exist",
			func() {
				luksDir := "/etc/luks"
				appConfig := config.AppConfig{
					Luksdir: luksDir,
				}
				conversion.AppConfig = &appConfig

				// Mock filesystem.Stat to indicate directory exists
				mockFileSystem.EXPECT().Stat(luksDir).Return(nil, nil)
				// Mock filesystem to return empty directory (no LUKS keys)
				mockFileSystem.EXPECT().ReadDir(luksDir).Return([]os.DirEntry{}, nil)

				mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArgs("--key").Return(mockCommandBuilder)

				err := conversion.addCommonArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)
	})

	Describe("addConversionExtraArgs", func() {
		It("adds selinux-relabel-at-boot when enabled",
			func() {
				appConfig.SelinuxRelabelAtBoot = true

				mockCommandBuilder.EXPECT().AddFlag("--selinux-relabel-at-boot").Return(mockCommandBuilder)

				conversion.addConversionExtraArgs(mockCommandBuilder)
			},
		)

		It("adds selinux-relabel-exclude for each configured directory",
			func() {
				appConfig.SelinuxRelabelExclude = []string{"/foo", "/bar"}

				mockCommandBuilder.EXPECT().AddArg("--selinux-relabel-exclude", "/foo").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("--selinux-relabel-exclude", "/bar").Return(mockCommandBuilder)

				conversion.addConversionExtraArgs(mockCommandBuilder)
			},
		)

		It("adds extra args when they are set",
			func() {
				appConfig.ExtraArgs = []string{"--arg1", "--arg2", "value"}

				mockCommandBuilder.EXPECT().AddExtraArgs("--arg1", "--arg2", "value").Return(mockCommandBuilder)

				conversion.addConversionExtraArgs(mockCommandBuilder)
			},
		)

		It("does nothing when extra args are nil",
			func() {
				appConfig.ExtraArgs = nil
				// No mock expectations - nothing should be called
				conversion.addConversionExtraArgs(mockCommandBuilder)
			},
		)

		It("calls AddExtraArgs with empty slice when extra args are empty",
			func() {
				appConfig.ExtraArgs = []string{}
				// Empty slice is not nil, so AddExtraArgs is still called
				mockCommandBuilder.EXPECT().AddExtraArgs().Return(mockCommandBuilder)
				conversion.addConversionExtraArgs(mockCommandBuilder)
			},
		)
	})

	Describe("addInspectorExtraArgs", func() {
		It("adds inspector extra args when they are set",
			func() {
				appConfig.InspectorExtraArgs = []string{"--inspector-arg1", "--inspector-arg2"}

				mockCommandBuilder.EXPECT().AddExtraArgs("--inspector-arg1", "--inspector-arg2").Return(mockCommandBuilder)

				conversion.addInspectorExtraArgs(mockCommandBuilder)
			},
		)

		It("does nothing when inspector extra args are nil",
			func() {
				appConfig.InspectorExtraArgs = nil
				// No mock expectations - nothing should be called
				conversion.addInspectorExtraArgs(mockCommandBuilder)
			},
		)
	})

	Describe("vSphere conversion args", func() {
		It("uses -it nfc when nbdkit-nfc plugin is present", func() {
			plugin, err := os.CreateTemp("", "nbdkit-nfc-plugin-*.so")
			Expect(err).ToNot(HaveOccurred())
			defer func() { _ = os.Remove(plugin.Name()) }()
			Expect(plugin.Close()).To(Succeed())
			appConfig.Source = config.VSPHERE
			appConfig.Workdir = "/var/tmp/v2v"
			appConfig.NewVmName = "new-vm"
			appConfig.LibvirtUrl = "vpx://user@vcenter.example.com/Datacenter/Cluster/esxi-host?no_verify=1"
			appConfig.SecretKey = "/etc/secret/secretKey"
			appConfig.HostName = "vcenter.example.com"
			appConfig.VmName = "test-vm"
			appConfig.Fingerprint = "AA:BB:CC"
			appConfig.NfcPluginPath = plugin.Name()

			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", appConfig.Workdir).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", appConfig.NewVmName).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "libvirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-ic", appConfig.LibvirtUrl).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-ip", appConfig.SecretKey).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--hostname", appConfig.HostName).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-it", "nfc").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-io", "nfc-thumbprint=AA:BB:CC").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("--").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("test-vm").Return(mockCommandBuilder)

			err = conversion.addVirtV2vArgs(mockCommandBuilder, nil)
			Expect(err).ToNot(HaveOccurred())
		})

	})

	Describe("NBD domain sources", func() {
		It("rewrites disk sources to NBD", func() {
			conversion.NbdDisks = []string{"nbd://10.0.0.5:10809", "nbds://10.0.0.5:10810"}

			domainXML := `<domain type='kvm'>
  <name>nbd-vm</name>
  <os><type arch='x86_64'>hvm</type></os>
  <devices>
    <disk type='file' device='disk'>
      <source file='[ds] vm/disk0.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='[ds] vm/disk1.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
    <interface type='bridge'>
      <mac address='00:50:56:9d:00:01'/>
    </interface>
  </devices>
</domain>`

			result, err := conversion.updateDiskSourcesToNbd(domainXML)
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(ContainSubstring(`protocol="nbd"`))
			Expect(result).To(ContainSubstring(`port="10809"`))
			Expect(result).To(ContainSubstring(`port="10810"`))
			Expect(result).To(ContainSubstring(`00:50:56:9d:00:01`))
			Expect(result).ToNot(ContainSubstring(`[ds] vm/disk0.vmdk`))
			Expect(result).ToNot(ContainSubstring(`tls=`))
		})
	})

	Describe("addVirtV2vRemoteInspectionArgs", func() {
		It("adds remote inspection disk args",
			func() {
				appConfig.RemoteInspectionDisks = []string{"[datastore1] vm/disk1.vmdk", "[datastore1] vm/disk2.vmdk"}

				mockCommandBuilder.EXPECT().AddArg("-io", "vddk-file=[datastore1] vm/disk1.vmdk").Return(mockCommandBuilder)
				mockCommandBuilder.EXPECT().AddArg("-io", "vddk-file=[datastore1] vm/disk2.vmdk").Return(mockCommandBuilder)

				err := conversion.addVirtV2vRemoteInspectionArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)

		It("returns error when no remote disks are supplied",
			func() {
				appConfig.RemoteInspectionDisks = []string{}

				err := conversion.addVirtV2vRemoteInspectionArgs(mockCommandBuilder)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(Equal("no remote disks were supplied"))
			},
		)
	})

	Describe("RunVirtV2vInPlaceDisk error cases", func() {
		It("returns error when command fails", func() {
			conversion.Disks = []*Disk{
				{Link: "/var/tmp/v2v/vm-sda"},
			}

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)

			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run().Return(errors.New("disk conversion failed"))

			err := conversion.RunVirtV2vInPlaceDisk(nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(Equal("disk conversion failed"))
		})

		It("returns error when addCommonArgs fails", func() {
			luksDir := "/etc/luks"
			appConfig.Luksdir = luksDir
			conversion.Disks = []*Disk{
				{Link: "/var/tmp/v2v/vm-sda"},
			}

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)

			mockFileSystem.EXPECT().Stat(luksDir).Return(nil, nil)
			mockFileSystem.EXPECT().ReadDir(luksDir).Return(nil, errors.New("permission denied"))

			err := conversion.RunVirtV2vInPlaceDisk(nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("error adding LUKS keys"))
		})
	})

	Describe("RunVirtV2VInspection with custom root disk", func() {
		It("passes custom root disk argument", func() {
			appConfig.InspectionOutputFile = config.InspectionOutputFile
			appConfig.RootDisk = "/dev/sdb"
			conversion.Disks = []*Disk{
				{Link: "/var/tmp/v2v/vm-sda"},
			}

			mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "/dev/sdb").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)

			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("RunVirtV2vInPlace with static IPs", func() {
		It("passes static IP arguments", func() {
			appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain
			appConfig.StaticIPs = "00:11:22:33:44:55:ip:192.168.1.100"

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--mac", "00:11:22:33:44:55:ip:192.168.1.100").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional(config.V2vInPlaceLibvirtDomain).Return(mockCommandBuilder)

			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)

			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2vInPlace(nil)
			Expect(err).ToNot(HaveOccurred())
		})

		It("returns error when addCommonArgs fails", func() {
			appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain
			luksDir := "/etc/luks"
			appConfig.Luksdir = luksDir

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)

			mockFileSystem.EXPECT().Stat(luksDir).Return(nil, nil)
			mockFileSystem.EXPECT().ReadDir(luksDir).Return(nil, errors.New("read error"))

			err := conversion.RunVirtV2vInPlace(nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("error adding LUKS keys"))
		})
	})

	Describe("addVirtV2vArgs", func() {
		It("adds OVA args and conversion extra args when source is OVA", func() {
			appConfig.Source = config.OVA
			appConfig.Workdir = "/var/tmp/v2v"
			appConfig.NewVmName = "new-vm"
			appConfig.DiskPath = "/path/to/disk.ova"
			appConfig.ExtraArgs = []string{"--custom-flag"}

			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "/var/tmp/v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "new-vm").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddExtraArgs("--custom-flag").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "ova").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/path/to/disk.ova").Return(mockCommandBuilder)

			err := conversion.addVirtV2vArgs(mockCommandBuilder, nil)
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects unknown source", func() {
			appConfig.Source = "unknown"
			appConfig.Workdir = "/var/tmp/v2v"
			appConfig.NewVmName = "new-vm"

			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "/var/tmp/v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "new-vm").Return(mockCommandBuilder)

			err := conversion.addVirtV2vArgs(mockCommandBuilder, nil)
			Expect(err).To(MatchError(ContainSubstring("unsupported migration source")))
		})

		It("adds selinux conversion args before vSphere guest name", func() {
			appConfig.Source = config.VSPHERE
			appConfig.Workdir = "/var/tmp/v2v"
			appConfig.NewVmName = "new-vm"
			appConfig.LibvirtUrl = "vpx://user@vcenter.example.com/Datacenter/Cluster/esxi-host?no_verify=1"
			appConfig.SecretKey = "/etc/secret/secretKey"
			appConfig.HostName = "vcenter.example.com"
			appConfig.VmName = "test-vm"
			appConfig.Fingerprint = "AA:BB:CC"
			appConfig.SelinuxRelabelAtBoot = true
			appConfig.SelinuxRelabelExclude = []string{"/foo"}

			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "/var/tmp/v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "new-vm").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("--selinux-relabel-at-boot").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--selinux-relabel-exclude", "/foo").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "libvirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-ic", appConfig.LibvirtUrl).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-ip", appConfig.SecretKey).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--hostname", appConfig.HostName).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("--").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("test-vm").Return(mockCommandBuilder)

			err := conversion.addVirtV2vArgs(mockCommandBuilder, nil)
			Expect(err).ToNot(HaveOccurred())
		})

		It("falls back to VmName when NewVmName is empty", func() {
			appConfig.Source = config.HYPERV
			appConfig.Workdir = "/var/tmp/v2v"
			appConfig.VmName = "test-win-vm"
			appConfig.NewVmName = ""
			appConfig.DiskPath = "/hyperv/test-win-vm.vhdx"

			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-o", "kubevirt").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-os", "/var/tmp/v2v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-on", "test-win-vm").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/hyperv/test-win-vm.vhdx").Return(mockCommandBuilder)

			err := conversion.addVirtV2vArgs(mockCommandBuilder, nil)
			Expect(err).ToNot(HaveOccurred())
		})

		It("places inline customize args before vSphere guest name", func() {
			appConfig.Source = config.VSPHERE
			appConfig.Workdir = "/var/tmp/v2v"
			appConfig.NewVmName = "new-vm"
			appConfig.LibvirtUrl = "vpx://user@vcenter.example.com/Datacenter/Cluster/esxi-host?no_verify=1"
			appConfig.SecretKey = "/etc/secret/secretKey"
			appConfig.HostName = "vcenter.example.com"
			appConfig.VmName = "test-vm"
			appConfig.Fingerprint = "AA:BB:CC"

			builder := &utils.CommandBuilderImpl{}
			builder.New("virt-v2v")
			err := conversion.addVirtV2vArgsExceptGuest(builder)
			Expect(err).ToNot(HaveOccurred())
			builder.AddArg("--run", "/var/tmp/v2v/scripts/rhel/run/network_config_util.sh")
			err = conversion.addVirtV2vGuestArgs(builder)
			Expect(err).ToNot(HaveOccurred())

			args := builder.Args
			runIdx := -1
			guestSepIdx := -1
			vmIdx := -1
			for i, arg := range args {
				switch arg {
				case "--run":
					runIdx = i
				case "--":
					guestSepIdx = i
				case "test-vm":
					vmIdx = i
				}
			}
			Expect(runIdx).To(BeNumerically(">=", 0))
			Expect(guestSepIdx).To(BeNumerically(">", runIdx))
			Expect(vmIdx).To(Equal(guestSepIdx + 1))
		})
	})

	Describe("addCommonArgs with LUKS files", func() {
		It("adds LUKS keys from files in directory", func() {
			luksDir := "/etc/luks"
			appConfig := config.AppConfig{
				Luksdir: luksDir,
			}
			conversion.AppConfig = &appConfig

			luksFiles := utils.ConvertMockDirEntryToOs([]utils.MockDirEntry{
				{FileName: "key1", FileIsDir: false},
				{FileName: "key2", FileIsDir: false},
			})

			mockFileSystem.EXPECT().Stat(luksDir).Return(nil, nil)
			mockFileSystem.EXPECT().ReadDir(luksDir).Return(luksFiles, nil)

			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArgs("--key", "all:file:/etc/luks/key1", "all:file:/etc/luks/key2").Return(mockCommandBuilder)

			err := conversion.addCommonArgs(mockCommandBuilder)
			Expect(err).ToNot(HaveOccurred())
		})

		It("returns error when LUKS directory read fails", func() {
			luksDir := "/etc/luks"
			appConfig := config.AppConfig{
				Luksdir: luksDir,
			}
			conversion.AppConfig = &appConfig

			mockFileSystem.EXPECT().Stat(luksDir).Return(nil, nil)
			mockFileSystem.EXPECT().ReadDir(luksDir).Return(nil, errors.New("permission denied"))

			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)

			err := conversion.addCommonArgs(mockCommandBuilder)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("error adding LUKS keys"))
		})
	})

	Describe("addVirtV2vRemoteInspectionArgs with multiple disks", func() {
		It("adds all remote inspection disk args", func() {
			appConfig.RemoteInspectionDisks = []string{
				"[datastore1] vm/disk1.vmdk",
				"[datastore1] vm/disk2.vmdk",
				"[datastore2] vm/disk3.vmdk",
			}

			mockCommandBuilder.EXPECT().AddArg("-io", "vddk-file=[datastore1] vm/disk1.vmdk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-io", "vddk-file=[datastore1] vm/disk2.vmdk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-io", "vddk-file=[datastore2] vm/disk3.vmdk").Return(mockCommandBuilder)

			err := conversion.addVirtV2vRemoteInspectionArgs(mockCommandBuilder)
			Expect(err).ToNot(HaveOccurred())
		})

		It("uses nfc-file when nbdkit-nfc plugin is present",
			func() {
				plugin, err := os.CreateTemp("", "nbdkit-nfc-plugin-*.so")
				Expect(err).ToNot(HaveOccurred())
				defer func() { _ = os.Remove(plugin.Name()) }()
				Expect(plugin.Close()).To(Succeed())
				appConfig.NfcPluginPath = plugin.Name()
				appConfig.RemoteInspectionDisks = []string{"[datastore1] vm/disk1.vmdk"}

				mockCommandBuilder.EXPECT().AddArg("-io", "nfc-file=[datastore1] vm/disk1.vmdk").Return(mockCommandBuilder)

				err = conversion.addVirtV2vRemoteInspectionArgs(mockCommandBuilder)
				Expect(err).ToNot(HaveOccurred())
			},
		)
	})

	Describe("updateDiskPaths", func() {
		It("updates file source disk paths in domain XML",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).ToNot(ContainSubstring("/original/path/disk.vmdk"))
				Expect(result).To(ContainSubstring(`<driver name="qemu" type="qcow2"`))
			},
		)

		It("updates block source disk paths in domain XML",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='block' device='disk'>
      <source dev='/dev/original-block'/>
      <target dev='sda' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).ToNot(ContainSubstring("/dev/original-block"))
				Expect(result).To(ContainSubstring(`<driver name="qemu" type="qcow2"`))
			},
		)

		It("handles multiple disks",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
					{Link: "/var/tmp/v2v/vm-sdb"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sdb"))
			},
		)

		It("handles empty devices section",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).ToNot(ContainSubstring("/var/tmp/v2v/vm-sda"))
			},
		)

		It("returns error for invalid XML",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				invalidXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk.vmdk'/>
    <!-- Missing closing tags -->`

				_, err := conversion.UpdateDiskPaths(invalidXML)
				Expect(err).To(HaveOccurred())
			},
		)

		It("handles more disks in XML than available",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				// First disk should be updated
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				// Extra disks beyond available are removed from output
				Expect(result).ToNot(ContainSubstring("/original/path/disk2.vmdk"))
				Expect(result).ToNot(ContainSubstring("sdb"))
			},
		)

		It("skips cdrom devices and updates only regular disks",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom.iso'/>
      <target dev='hda' bus='ide'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).ToNot(ContainSubstring("cdrom.iso"))
				Expect(result).ToNot(ContainSubstring("cdrom"))
			},
		)

		It("skips cdrom between regular disks without affecting disk index",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
					{Link: "/var/tmp/v2v/vm-sdb"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom.iso'/>
      <target dev='hda' bus='ide'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sdb"))
				Expect(result).ToNot(ContainSubstring("cdrom.iso"))
				Expect(result).ToNot(ContainSubstring("cdrom"))
				Expect(result).ToNot(ContainSubstring("/original/path/disk1.vmdk"))
				Expect(result).ToNot(ContainSubstring("/original/path/disk2.vmdk"))
			},
		)

		It("handles only cdrom devices with no regular disks",
			func() {
				conversion.Disks = []*Disk{}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom1.iso'/>
      <target dev='hda' bus='ide'/>
    </disk>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom2.iso'/>
      <target dev='hdb' bus='ide'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).ToNot(ContainSubstring("cdrom1.iso"))
				Expect(result).ToNot(ContainSubstring("cdrom2.iso"))
				Expect(result).ToNot(ContainSubstring("cdrom"))
			},
		)

		It("skips cdrom at the end after regular disks",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom.iso'/>
      <target dev='hda' bus='ide'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).ToNot(ContainSubstring("cdrom.iso"))
				Expect(result).ToNot(ContainSubstring("cdrom"))
			},
		)

		It("skips multiple cdroms interspersed with multiple disks",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
					{Link: "/var/tmp/v2v/vm-sdb"},
					{Link: "/var/tmp/v2v/vm-sdc"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom1.iso'/>
      <target dev='hda' bus='ide'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom2.iso'/>
      <target dev='hdb' bus='ide'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk3.vmdk'/>
      <target dev='sdc' bus='scsi'/>
    </disk>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom3.iso'/>
      <target dev='hdc' bus='ide'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sdb"))
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sdc"))
				Expect(result).ToNot(ContainSubstring("cdrom"))
				Expect(result).ToNot(ContainSubstring(".iso"))
			},
		)

		It("uses qcow2 driver type for disk", func() {
			conversion.Disks = []*Disk{
				{Link: "/var/tmp/v2v/vm-sda"},
			}

			domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
  </devices>
</domain>`

			result, err := conversion.UpdateDiskPaths(domainXML)
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
			Expect(result).To(ContainSubstring(`type="qcow2"`))
			Expect(result).ToNot(ContainSubstring(`type="raw"`))
		})

		It("uses qcow2 driver type for multiple disks", func() {
			conversion.Disks = []*Disk{
				{Link: "/var/tmp/v2v/vm-sda"},
				{Link: "/var/tmp/v2v/vm-sdb"},
			}

			domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
  </devices>
</domain>`

			result, err := conversion.UpdateDiskPaths(domainXML)
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
			Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sdb"))
			Expect(result).To(ContainSubstring(`type="qcow2"`))
			Expect(result).ToNot(ContainSubstring(`type="raw"`))
		})

		It("handles more XML disks than available when cdroms are present",
			func() {
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='cdrom'>
      <source file='/original/path/cdrom.iso'/>
      <target dev='hda' bus='ide'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1.vmdk'/>
      <target dev='sda' bus='scsi'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2.vmdk'/>
      <target dev='sdb' bus='scsi'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).ToNot(ContainSubstring("cdrom"))
				Expect(result).ToNot(ContainSubstring("/original/path/disk2.vmdk"))
			},
		)
		It("drops the excluded disk and realigns remaining disks when excludeDisks is set (MTV-7136)",
			func() {
				appConfig.ExcludeDiskBusAddresses = "scsi0:1"
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
					{Link: "/var/tmp/v2v/vm-sdb"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk0.vmdk'/>
      <target dev='sda' bus='scsi'/>
      <address type='drive' controller='0' bus='0' target='0' unit='0'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk1-excluded.vmdk'/>
      <target dev='sdb' bus='scsi'/>
      <address type='drive' controller='0' bus='0' target='0' unit='1'/>
    </disk>
    <disk type='file' device='disk'>
      <source file='/original/path/disk2-boot.vmdk'/>
      <target dev='sdc' bus='scsi'/>
      <address type='drive' controller='0' bus='0' target='0' unit='2'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				// disk0 (scsi0:0) and disk2 (scsi0:2, the boot disk) are kept and
				// mapped, in order, onto the two attached disks.
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sdb"))
				// The excluded disk (scsi0:1) is dropped entirely, not merged
				// into another disk's entry.
				Expect(result).ToNot(ContainSubstring("disk1-excluded"))
				Expect(result).ToNot(ContainSubstring("disk0.vmdk"))
				Expect(result).ToNot(ContainSubstring("disk2-boot.vmdk"))
				// Exactly 2 disks should remain (the excluded one is gone, not
				// just skipped-over while still counting towards the XML).
				Expect(strings.Count(result, "<disk ")).To(Equal(2))
			},
		)

		It("ignores excludeDisks bus addresses that don't match the domain XML",
			func() {
				appConfig.ExcludeDiskBusAddresses = "scsi0:5"
				conversion.Disks = []*Disk{
					{Link: "/var/tmp/v2v/vm-sda"},
				}

				domainXML := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <source file='/original/path/disk0.vmdk'/>
      <target dev='sda' bus='scsi'/>
      <address type='drive' controller='0' bus='0' target='0' unit='0'/>
    </disk>
  </devices>
</domain>`

				result, err := conversion.UpdateDiskPaths(domainXML)
				Expect(err).ToNot(HaveOccurred())
				Expect(result).To(ContainSubstring("/var/tmp/v2v/vm-sda"))
			},
		)
	})

	Describe("XfsCompatibility", func() {
		It("omits --no-fstrim for RunVirtV2VInspection", func() {
			appConfig.InspectionOutputFile = config.InspectionOutputFile
			appConfig.XfsCompatibility = true
			conversion.Disks = []*Disk{{Link: "/var/tmp/v2v/vm-sda"}}

			mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})

		It("omits --no-fstrim for RunVirtV2vInPlace", func() {
			appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain
			appConfig.XfsCompatibility = true

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional(config.V2vInPlaceLibvirtDomain).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2vInPlace(nil)
			Expect(err).ToNot(HaveOccurred())
		})

		It("omits --no-fstrim for RunVirtV2vInPlaceDisk", func() {
			appConfig.XfsCompatibility = true
			conversion.Disks = []*Disk{{Link: "/var/tmp/v2v/vm-sda"}}

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2vInPlaceDisk(nil)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("Upstream image (SupportsNoFstrim=false)", func() {
		It("omits --no-fstrim for RunVirtV2VInspection on upstream images", func() {
			appConfig.InspectionOutputFile = config.InspectionOutputFile
			appConfig.SupportsNoFstrim = false
			conversion.Disks = []*Disk{{Link: "/var/tmp/v2v/vm-sda"}}

			mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})

		It("omits --no-fstrim for RunVirtV2vInPlace on upstream images", func() {
			appConfig.LibvirtDomainFile = config.V2vInPlaceLibvirtDomain
			appConfig.SupportsNoFstrim = false

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "libvirtxml").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional(config.V2vInPlaceLibvirtDomain).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2vInPlace(nil)
			Expect(err).ToNot(HaveOccurred())
		})

		It("omits --no-fstrim for RunVirtV2vInPlaceDisk on upstream images", func() {
			appConfig.SupportsNoFstrim = false
			conversion.Disks = []*Disk{{Link: "/var/tmp/v2v/vm-sda"}}

			mockCommandBuilder.EXPECT().New("virt-v2v-in-place").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/vm-sda").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()

			err := conversion.RunVirtV2vInPlaceDisk(nil)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Context("fstrim opt-out of --no-fstrim", func() {
		prepareInspection := func() {
			appConfig.InspectionOutputFile = config.InspectionOutputFile
			conversion.Disks = []*Disk{
				{Link: "/var/tmp/v2v/new-vm-name-sda"},
			}
			mockCommandBuilder.EXPECT().New("virt-v2v-inspector").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-v").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddFlag("-x").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-if", "raw").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-i", "disk").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("-O", config.InspectionOutputFile).Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddArg("--root", "first").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().AddPositional("/var/tmp/v2v/new-vm-name-sda").Return(mockCommandBuilder)
			mockCommandBuilder.EXPECT().Build().Return(mockCommandExecutor)
			mockCommandExecutor.EXPECT().SetStdout(os.Stdout)
			mockCommandExecutor.EXPECT().SetStderr(os.Stderr)
			mockCommandExecutor.EXPECT().Run()
		}

		It("omits --no-fstrim when fstrim is requested", func() {
			appConfig.Fstrim = true
			prepareInspection()
			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})

		It("omits --no-fstrim when xfs compatibility is requested", func() {
			appConfig.XfsCompatibility = true
			prepareInspection()
			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})

		It("passes --no-fstrim when neither fstrim nor xfs compatibility is requested", func() {
			mockCommandBuilder.EXPECT().AddFlag("--no-fstrim").Return(mockCommandBuilder)
			prepareInspection()
			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})

		It("omits --no-fstrim on binaries without the flag even without a request", func() {
			appConfig.SupportsNoFstrim = false
			prepareInspection()
			err := conversion.RunVirtV2VInspection()
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("rootDiskIndex", func() {
		DescribeTable("maps V2V_RootDisk device strings",
			func(device string, want int) {
				Expect(rootDiskIndex(device)).To(Equal(want))
			},
			Entry("/dev/sda", "/dev/sda", 0),
			Entry("/dev/sdb", "/dev/sdb", 1),
			Entry("/dev/sdc", "/dev/sdc", 2),
			Entry("/dev/sdaa", "/dev/sdaa", 26),
			Entry("first keyword", "first", -1),
			Entry("empty", "", -1),
			Entry("partition on sda", "/dev/sda2", 0),
			Entry("partition on sdb", "/dev/sdb2", 1),
			Entry("partition on sdaa", "/dev/sdaa2", 26),
			Entry("nvme path", "/dev/nvme0n1", -1),
		)
	})

	Describe("customizeDiskIndex", func() {
		DescribeTable("prefers RootDisk, then inspection root, then boot-order",
			func(rootDisk string, inspection utils.InspectionV2V, want int) {
				Expect(customizeDiskIndex(rootDisk, inspection)).To(Equal(want))
			},
			Entry("plan RootDisk wins", "/dev/sdc", utils.InspectionV2V{
				OS:    utils.InspectionOS{Root: "/dev/sdb2"},
				Disks: []utils.InspectionDisk{{Index: 1, BootOrder: 1}},
			}, 2),
			Entry("inspection root when plan unset", "", utils.InspectionV2V{
				OS: utils.InspectionOS{Root: "/dev/sdb2"},
			}, 1),
			Entry("boot-order when root unknown", "", utils.InspectionV2V{
				Disks: []utils.InspectionDisk{
					{Index: 0, BootOrder: 2},
					{Index: 1, BootOrder: 1},
				},
			}, 1),
			Entry("unknown falls through", "", utils.InspectionV2V{}, -1),
		)
	})

	Describe("RunCustomize disk selection", func() {
		It("errors when there are no disks", func() {
			conversion.Disks = nil
			err := conversion.RunCustomize(utils.InspectionV2V{})
			Expect(err).To(MatchError("no disks found for customization"))
		})
	})
})
