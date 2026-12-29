package populator

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/object"
)

type cancelExecutor struct {
	poll       func(call int) (*vmkfstoolsTask, error)
	polls      int
	cleaned    bool
	cleanupErr error
}

func (e *cancelExecutor) StartClone(context.Context, *object.HostSystem, string, string, string) (*vmkfstoolsTask, error) {
	return &vmkfstoolsTask{TaskId: "t1"}, nil
}

func (e *cancelExecutor) GetTaskStatus(context.Context, *object.HostSystem, string, string) (*vmkfstoolsTask, error) {
	e.polls++
	return e.poll(e.polls)
}

func (e *cancelExecutor) CleanupTask(ctx context.Context, _ *object.HostSystem, _, _ string) error {
	e.cleaned = true
	e.cleanupErr = ctx.Err()
	return nil
}

var _ = Describe("ExecuteCloneTask failure paths", func() {
	run := func(ctx context.Context, executor TaskExecutor) error {
		return ExecuteCloneTask(ctx, executor, nil, "ds1", "src", "dst", make(chan uint64, 10), make(chan int, 10))
	}

	It("cleans up with a live context after cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		executor := &cancelExecutor{poll: func(int) (*vmkfstoolsTask, error) {
			cancel()
			return &vmkfstoolsTask{}, nil
		}}

		Expect(run(ctx, executor)).To(MatchError(context.Canceled))
		Expect(executor.cleaned).To(BeTrue())
		Expect(executor.cleanupErr).ToNot(HaveOccurred())
	})

	It("survives a failed status poll", func() {
		executor := &cancelExecutor{poll: func(call int) (*vmkfstoolsTask, error) {
			if call == 1 || call == 3 {
				return nil, errors.New("connection reset")
			}
			return &vmkfstoolsTask{ExitCode: "0"}, nil
		}}

		Expect(run(context.Background(), executor)).To(Succeed())
	})

	It("gives up after repeated failed status polls", func() {
		executor := &cancelExecutor{poll: func(int) (*vmkfstoolsTask, error) {
			return nil, errors.New("connection reset")
		}}

		Expect(run(context.Background(), executor)).To(MatchError(ContainSubstring("connection reset")))
		Expect(executor.polls).To(Equal(3))
		Expect(executor.cleaned).To(BeTrue())
	})
})
