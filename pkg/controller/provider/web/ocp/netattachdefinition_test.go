package ocp

import (
	"errors"
	"net/http"
	"testing"

	. "github.com/onsi/gomega"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestListStatus(t *testing.T) {
	g := NewWithT(t)

	g.Expect(listStatus(k8serr.NewForbidden(
		schema.GroupResource{Group: "k8s.cni.cncf.io", Resource: "network-attachment-definitions"},
		"list",
		errors.New("denied"),
	))).To(Equal(http.StatusForbidden))

	g.Expect(listStatus(k8serr.NewUnauthorized("no token"))).To(Equal(http.StatusUnauthorized))

	g.Expect(listStatus(errors.New("boom"))).To(Equal(http.StatusInternalServerError))
}
