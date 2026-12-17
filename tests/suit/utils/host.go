// Package utils provides helpers to wait for Host conditions in e2e tests.
package utils

import (
	"context"
	"time"

	forkliftv1 "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// WaitForHostConditionWithTimeout waits until the Host carries the given
// condition type with status True.
func WaitForHostConditionWithTimeout(cl crclient.Client, namespace, hostName, conditionType string, timeout time.Duration) (*forkliftv1.Host, error) {
	return WaitForHostAnyConditionWithTimeout(cl, namespace, hostName, []string{conditionType}, timeout)
}

// WaitForHostAnyConditionWithTimeout waits until the Host carries any of the
// given condition types with status True.
func WaitForHostAnyConditionWithTimeout(cl crclient.Client, namespace, hostName string, conditionTypes []string, timeout time.Duration) (*forkliftv1.Host, error) {
	identifier := types.NamespacedName{Namespace: namespace, Name: hostName}

	host := &forkliftv1.Host{}
	err := wait.PollUntilContextTimeout(context.TODO(), 3*time.Second, timeout, true, func(context.Context) (bool, error) {
		if err := cl.Get(context.TODO(), identifier, host); err != nil {
			return false, err
		}
		for _, conditionType := range conditionTypes {
			if host.Status.HasCondition(conditionType) {
				return true, nil
			}
		}
		return false, nil
	})
	return host, err
}
