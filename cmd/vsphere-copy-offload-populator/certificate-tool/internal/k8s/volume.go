package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
)

// TargetVolumeArgs waits for a claim to be bound and returns the populator
// arguments describing the volume behind it.
//
// The populator does not read the PersistentVolume itself, so whatever
// launches it has to supply these. In a migration the populator controller
// does it; here the certification tool stands in for that controller.
func TargetVolumeArgs(ctx context.Context, clientset *kubernetes.Clientset, namespace, pvcName string, timeout time.Duration) ([]string, error) {
	var volumeName string
	err := wait.PollUntilContextTimeout(ctx, 5*time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			pvc, err := clientset.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, pvcName, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			volumeName = pvc.Spec.VolumeName
			return volumeName != "", nil
		})
	if err != nil {
		return nil, fmt.Errorf("claim %s/%s was not bound to a volume: %w", namespace, pvcName, err)
	}

	pv, err := clientset.CoreV1().PersistentVolumes().Get(ctx, volumeName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to read volume %s: %w", volumeName, err)
	}
	if pv.Spec.CSI == nil || pv.Spec.CSI.VolumeHandle == "" {
		return nil, fmt.Errorf("volume %s has no CSI volume handle", pv.Name)
	}

	attributes, err := json.Marshal(pv.Spec.CSI.VolumeAttributes)
	if err != nil {
		return nil, fmt.Errorf("failed to encode the volume attributes of %s: %w", pv.Name, err)
	}

	return []string{
		"--pv-name=" + pv.Name,
		"--pv-volume-handle=" + pv.Spec.CSI.VolumeHandle,
		"--pv-volume-attributes=" + string(attributes),
	}, nil
}
