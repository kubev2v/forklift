package populator

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/object"
)

type scriptedExecutor struct {
	statuses []vmkfstoolsTask
}

func (s *scriptedExecutor) StartClone(context.Context, *object.HostSystem, string, string, string) (*vmkfstoolsTask, error) {
	return &vmkfstoolsTask{TaskId: "t1"}, nil
}

func (s *scriptedExecutor) GetTaskStatus(context.Context, *object.HostSystem, string, string) (*vmkfstoolsTask, error) {
	status := s.statuses[0]
	if len(s.statuses) > 1 {
		s.statuses = s.statuses[1:]
	}
	return &status, nil
}

func (s *scriptedExecutor) CleanupTask(context.Context, *object.HostSystem, string, string) error {
	return nil
}

var _ = Describe("ExecuteCloneTask progress", func() {
	It("sends only percentages between 0 and 100", func() {
		executor := &scriptedExecutor{statuses: []vmkfstoolsTask{
			{LastLine: "Cloning disk '/vmfs/volumes/ds1/vm/vm.vmdk'..."},
			{LastLine: "Clone: 50% done.", ExitCode: "0"},
		}}
		progress := make(chan uint64, 10)
		xcopyUsed := make(chan int, 10)

		Expect(ExecuteCloneTask(context.Background(), executor, nil, "ds1", "src", "dst", progress, xcopyUsed)).To(Succeed())

		close(progress)
		var sent []uint64
		for p := range progress {
			sent = append(sent, p)
		}
		Expect(sent).To(HaveEach(BeNumerically("<=", 100)))
		Expect(sent).To(ContainElement(uint64(50)))
	})
})
