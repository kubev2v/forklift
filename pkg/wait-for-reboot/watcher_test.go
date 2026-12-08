package waitforreboot

import (
	"testing"
	"time"

	core "k8s.io/api/core/v1"
	cnv "kubevirt.io/api/core/v1"
)

func TestVMIStartFailureReason(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		vmi  *cnv.VirtualMachineInstance
		want string
	}{
		{
			name: "nil VMI",
			vmi:  nil,
			want: "",
		},
		{
			name: "running VMI without conditions",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{Phase: cnv.Running},
			},
			want: "",
		},
		{
			name: "scheduling VMI without conditions may still start",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{Phase: cnv.Scheduling},
			},
			want: "",
		},
		{
			name: "scheduled pod is not a failure",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{
					Phase: cnv.Scheduling,
					Conditions: []cnv.VirtualMachineInstanceCondition{
						{
							Type:   podScheduledCondition,
							Status: core.ConditionTrue,
						},
					},
				},
			},
			want: "",
		},
		{
			name: "unschedulable VMI fails fast with reason and message",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{
					Phase: cnv.Scheduling,
					Conditions: []cnv.VirtualMachineInstanceCondition{
						{
							Type:    podScheduledCondition,
							Status:  core.ConditionFalse,
							Reason:  "Unschedulable",
							Message: "0/3 nodes are available: 3 Insufficient memory.",
						},
					},
				},
			},
			want: "Unschedulable (0/3 nodes are available: 3 Insufficient memory.)",
		},
		{
			name: "unschedulable VMI without message",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{
					Phase: cnv.Scheduling,
					Conditions: []cnv.VirtualMachineInstanceCondition{
						{
							Type:   podScheduledCondition,
							Status: core.ConditionFalse,
							Reason: "Unschedulable",
						},
					},
				},
			},
			want: "Unschedulable",
		},
		{
			name: "unschedulable VMI without reason",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{
					Phase: cnv.Scheduling,
					Conditions: []cnv.VirtualMachineInstanceCondition{
						{
							Type:   podScheduledCondition,
							Status: core.ConditionFalse,
						},
					},
				},
			},
			want: "unknown reason",
		},
		{
			name: "failed VMI fails fast",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{Phase: cnv.Failed},
			},
			want: "phase is Failed",
		},
		{
			name: "other conditions are ignored",
			vmi: &cnv.VirtualMachineInstance{
				Status: cnv.VirtualMachineInstanceStatus{
					Phase: cnv.Scheduling,
					Conditions: []cnv.VirtualMachineInstanceCondition{
						{
							Type:   cnv.VirtualMachineInstanceReady,
							Status: core.ConditionFalse,
							Reason: "NotReadyYet",
						},
						{
							Type:   podScheduledCondition,
							Status: core.ConditionTrue,
						},
					},
				},
			},
			want: "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := vmiStartFailureReason(c.vmi)
			if got != c.want {
				t.Errorf("vmiStartFailureReason() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestVMIStartCheckGraceIsReasonable(t *testing.T) {
	t.Parallel()
	// The grace period must be long enough to ride out transient scheduling
	// delays but far below the default overall timeout.
	if vmiStartCheckGrace >= time.Duration(defaultOverallSec)*time.Second {
		t.Fatalf("grace %s must be below the default overall timeout %s",
			vmiStartCheckGrace, time.Duration(defaultOverallSec)*time.Second)
	}
}

func TestPodScheduledConditionValue(t *testing.T) {
	t.Parallel()
	// Kubevirt propagates the virt-launcher pod's PodScheduled condition
	// onto the VMI using the pod condition type as the string value.
	if string(podScheduledCondition) != "PodScheduled" {
		t.Fatalf("podScheduledCondition = %q, want PodScheduled", string(podScheduledCondition))
	}
}
