package blockdev_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kubev2v/forklift/pkg/nbd/blockdev"
)

var _ = Describe("Discover", func() {
	It("excludes disks with mounted descendants", func(ctx SpecContext) {
		t := GinkgoT()
		dir := t.TempDir()
		const lsblk = `#!/bin/sh
cat <<EOF
{"blockdevices":[
  {"name":"$DEVROOT/test-root","type":"disk","children":[{"type":"part","mountpoint":"/"}]},
  {"name":"$DEVROOT/test-data","type":"disk","children":[{"type":"part","children":[{"type":"lvm","mountpoint":"/data"}]}]},
  {"name":"$DEVROOT/test-snapshot-b","type":"disk","size":4096},
  {"name":"$DEVROOT/test-snapshot-a","type":"disk","size":8192,"children":[{"type":"part"}]}
]}
EOF
`
		const udev = `#!/bin/sh
for path do :; done
echo "ID_WWN=wwn-${path##*/}"
`
		for name, script := range map[string]string{"lsblk": lsblk, "udevadm": udev} {
			Expect(os.WriteFile(filepath.Join(dir, name), []byte(script), 0700)).To(Succeed())
		}
		for _, name := range []string{"test-root", "test-data", "test-snapshot-a", "test-snapshot-b"} {
			Expect(os.WriteFile(filepath.Join(dir, name), nil, 0600)).To(Succeed())
		}
		t.Setenv("DEVROOT", dir)
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		disks, err := blockdev.Discover(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(disks).To(HaveLen(2))
		Expect(disks[0].WWID).To(Equal("wwn-test-snapshot-a"))
		Expect(disks[1].WWID).To(Equal("wwn-test-snapshot-b"))
	})
})
