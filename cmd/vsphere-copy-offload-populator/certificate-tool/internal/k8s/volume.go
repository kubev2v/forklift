package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

// binderImage is a no-op container used only to schedule a consumer so
// WaitForFirstConsumer storage classes can provision the fixture claim.
const binderImage = "registry.k8s.io/pause:3.9"

// TargetVolumeArgs waits for a claim to be bound and returns the populator
// arguments describing the volume behind it.
//
// The populator does not read the PersistentVolume itself, so whatever
// launches it has to supply these. In a migration the populator controller
// does it; here the certification tool stands in for that controller.
//
// For WaitForFirstConsumer classes a short-lived binder pod is created first
// so the claim can provision before the worker starts. The binder is removed
// and observed gone before returning so an RWO volume is free for the worker.
func TargetVolumeArgs(ctx context.Context, clientset *kubernetes.Clientset, namespace, pvcName string, timeout time.Duration) ([]string, error) {
	pvc, err := clientset.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, pvcName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get claim %s/%s: %w", namespace, pvcName, err)
	}

	binderName := pvcName + "-bind"
	if pvc.Spec.VolumeName == "" {
		if err := ensureBinderPod(ctx, clientset, namespace, binderName, pvcName); err != nil {
			return nil, err
		}
	}

	var volumeName string
	err = wait.PollUntilContextTimeout(ctx, 5*time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			pvc, err := clientset.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, pvcName, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			volumeName = pvc.Spec.VolumeName
			return volumeName != "", nil
		})
	if err != nil {
		_ = deleteBinderAndWait(ctx, clientset, namespace, binderName, timeout)
		return nil, fmt.Errorf("claim %s/%s was not bound to a volume: %w", namespace, pvcName, err)
	}

	pv, err := clientset.CoreV1().PersistentVolumes().Get(ctx, volumeName, metav1.GetOptions{})
	if err != nil {
		_ = deleteBinderAndWait(ctx, clientset, namespace, binderName, timeout)
		return nil, fmt.Errorf("failed to read volume %s: %w", volumeName, err)
	}
	if pv.Spec.CSI == nil || pv.Spec.CSI.VolumeHandle == "" {
		_ = deleteBinderAndWait(ctx, clientset, namespace, binderName, timeout)
		return nil, fmt.Errorf("volume %s has no CSI volume handle", pv.Name)
	}

	attrs := pv.Spec.CSI.VolumeAttributes
	if attrs == nil {
		attrs = map[string]string{}
	}
	attributes, err := json.Marshal(attrs)
	if err != nil {
		_ = deleteBinderAndWait(ctx, clientset, namespace, binderName, timeout)
		return nil, fmt.Errorf("failed to encode the volume attributes of %s: %w", pv.Name, err)
	}

	// Always remove a binder before the worker attaches. A prior interrupted
	// run can leave pvcName-bind running after the claim is already bound, in
	// which case this call never created one but the RWO volume is still held.
	if err := deleteBinderAndWait(ctx, clientset, namespace, binderName, timeout); err != nil {
		return nil, err
	}

	return []string{
		"--pv-name=" + pv.Name,
		"--pv-volume-handle=" + pv.Spec.CSI.VolumeHandle,
		"--pv-volume-attributes=" + string(attributes),
	}, nil
}

func ensureBinderPod(ctx context.Context, clientset *kubernetes.Clientset, namespace, podName, pvcName string) error {
	_, err := clientset.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to get binder pod %s/%s: %w", namespace, podName, err)
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      podName,
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Volumes: []corev1.Volume{{
				Name: "target",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
				},
			}},
			Containers: []corev1.Container{{
				Name:  "bind",
				Image: binderImage,
				VolumeDevices: []corev1.VolumeDevice{{
					Name:       "target",
					DevicePath: "/dev/block",
				}},
			}},
		},
	}
	if _, err := clientset.CoreV1().Pods(namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("failed to create binder pod %s/%s: %w", namespace, podName, err)
	}
	klog.Infof("Created binder pod %s/%s for WaitForFirstConsumer claim %s", namespace, podName, pvcName)
	return nil
}

// deleteBinderAndWait deletes the binder and waits until it is gone so the
// RWO volume can be attached to the worker.
func deleteBinderAndWait(ctx context.Context, clientset *kubernetes.Clientset, namespace, podName string, timeout time.Duration) error {
	err := clientset.CoreV1().Pods(namespace).Delete(ctx, podName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete binder pod %s/%s: %w", namespace, podName, err)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			_, err := clientset.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		})
	if err != nil {
		return fmt.Errorf("binder pod %s/%s did not finish terminating: %w", namespace, podName, err)
	}
	return nil
}
