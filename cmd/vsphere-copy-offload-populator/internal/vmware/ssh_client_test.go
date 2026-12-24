package vmware

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	vmkfstoolswrapper "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/vmkfstools-wrapper"
	"github.com/kubev2v/forklift/pkg/lib/util"
	"golang.org/x/crypto/ssh"
)

// sentCommand returns the exec string ExecuteCommand puts on the wire.
func sentCommand(t *testing.T, datastore, operation string, args ...string) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_, channels, requests, err := ssh.NewServerConn(conn, serverConfig)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(requests)
		for newChannel := range channels {
			channel, channelRequests, err := newChannel.Accept()
			if err != nil {
				return
			}
			for request := range channelRequests {
				var payload struct{ Command string }
				if request.Type != "exec" || ssh.Unmarshal(request.Payload, &payload) != nil {
					continue
				}
				received <- payload.Command
				_ = request.Reply(true, nil)
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				_ = channel.Close()
			}
		}
	}()

	client, err := ssh.Dial("tcp", listener.Addr().String(), &ssh.ClientConfig{
		User:            "root",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &ESXiSSHClient{sshClient: client}
	defer c.Close()
	if _, err := c.ExecuteCommand(context.Background(), datastore, operation, args...); err != nil {
		t.Fatal(err)
	}
	return <-received
}

// Runs the client command through the authorized_keys template and the wrapper.
func TestSSHCloneCommandReachesWrapper(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	for name, tc := range map[string]struct{ datastore, folder string }{
		"no spaces":               {"ds1", "vm"},
		"space in VM folder":      {"ds1", "web server"},
		"space in datastore name": {"datastore1 (1)", "vm"},
		"percent in VM folder":    {"ds1", "100%25 test %20"},
		"percent next to a space": {"ds1", "50% off %2 0 %%20"},
	} {
		t.Run(name, func(t *testing.T) {
			source := "/vmfs/volumes/" + tc.datastore + "/" + tc.folder + "/" + tc.folder + ".vmdk"
			target := "/vmfs/devices/disks/naa.1"
			command := sentCommand(t, tc.datastore, "--clone", "-s", source, "-t", target)

			root := t.TempDir()
			write := func(path, content string) {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.ReplaceAll(content, "\r\n", "\n")), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(root, tc.datastore, "secure-vmkfstools-wrapper"), string(vmkfstoolswrapper.Script))
			write(filepath.Join(root, "bin", "logger"), "#!/bin/sh\n")
			write(filepath.Join(root, "bin", "vsish"), "#!/bin/sh\n")
			write(filepath.Join(root, "bin", "setsid"), "#!/bin/sh\nsleep 1\n")

			// authorized_keys escapes the quotes; sshd removes the backslashes.
			template := strings.ReplaceAll(util.RestrictedSSHCommandTemplate, `\"`, `"`)
			template = strings.ReplaceAll(template, "/vmfs/volumes", filepath.ToSlash(root))
			// The wrapper needs bash features, and sh is dash on some distributions.
			shell := `"` + filepath.ToSlash(bash) + `" `
			template = strings.Replace(template, "sh -c ", shell+"-c ", 1)
			template = strings.Replace(template, "exec sh ", "exec "+shell, 1)
			run := func(original string) string {
				cmd := exec.Command(bash, "-c", template)
				cmd.Env = append(os.Environ(),
					"SSH_ORIGINAL_COMMAND="+original,
					"PATH="+filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
				out, _ := cmd.CombinedOutput()
				return string(out)
			}

			out := run(command)
			id := regexp.MustCompile(`"taskId": "([0-9a-f-]+)"`).FindStringSubmatch(out)
			if id == nil {
				t.Fatalf("clone did not start\ncommand: %s\noutput: %s", command, out)
			}
			defer run("DS=" + tc.datastore + ";CMD=--task-clean -i " + id[1])

			cat := exec.Command(bash, "-c", `cat "/tmp/vmkfstools-wrapper-$1/rdmfile"`, "bash", id[1])
			rdmfile, err := cat.Output()
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(rdmfile), source+"-rdmdisk-") {
				t.Fatalf("wrapper used source %q, want %q", rdmfile, source)
			}
		})
	}
}

// An older wrapper on the host does not decode, so these paths must arrive unchanged.
func TestSSHCommandKeepsPercentEscapedPaths(t *testing.T) {
	source := "/vmfs/volumes/ds1/server%2fweb-50%/disk%5c1.vmdk"
	command := sentCommand(t, "ds1", "--clone", "-s", source)
	if !strings.HasSuffix(command, " -s "+source) {
		t.Fatalf("source path was re-encoded: %s", command)
	}
}
