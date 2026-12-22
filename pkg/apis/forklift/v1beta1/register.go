/*
Copyright 2019 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package v1beta1 contains API Schema definitions for the migration v1beta1 API group.
// +k8s:openapi-gen=true
// +k8s:deepcopy-gen=package,register
// +k8s:conversion-gen=github.com/kubev2v/forklift/pkg/apis/migration
// +k8s:defaulter-gen=TypeMeta
// +groupName=forklift.konveyor.io
package v1beta1

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var SchemeGroupVersion = schema.GroupVersion{
	Group:   "forklift.konveyor.io",
	Version: "v1beta1",
}

// schemeBuilder is a minimal replacement for the deprecated
// sigs.k8s.io/controller-runtime/pkg/scheme.Builder, implemented using
// only apimachinery so API packages keep minimal dependencies.
type schemeBuilder struct {
	gv schema.GroupVersion
	b  runtime.SchemeBuilder
}

// Register adds one or more objects to the builder so they can be added
// to a Scheme. Register mutates b.
func (b *schemeBuilder) Register(objects ...runtime.Object) *schemeBuilder {
	gv := b.gv
	b.b = runtime.NewSchemeBuilder(append(b.b,
		func(s *runtime.Scheme) error {
			s.AddKnownTypes(gv, objects...)
			metav1.AddToGroupVersion(s, gv)
			return nil
		})...)
	return b
}

// AddToScheme adds all registered types to s.
func (b *schemeBuilder) AddToScheme(s *runtime.Scheme) error {
	return b.b.AddToScheme(s)
}

var SchemeBuilder = &schemeBuilder{gv: SchemeGroupVersion}

// TODO: find a better place for this, it would be nice to use it also to
// determine the plural configuration of a resource for the operator
func GetGroupResource(required runtime.Object) (groupresource schema.GroupResource, err error) {

	switch required.(type) {
	case *Provider:
		groupresource = schema.GroupResource{
			Group:    SchemeGroupVersion.Group,
			Resource: "providers",
		}
	case *Plan:
		groupresource = schema.GroupResource{
			Group:    SchemeGroupVersion.Group,
			Resource: "plans",
		}
	case *Migration:
		groupresource = schema.GroupResource{
			Group:    SchemeGroupVersion.Group,
			Resource: "migrations",
		}
	case *CopyAppliance:
		groupresource = schema.GroupResource{
			Group:    SchemeGroupVersion.Group,
			Resource: "copyappliances",
		}
	case *StorageMap:
		groupresource = schema.GroupResource{
			Group:    SchemeGroupVersion.Group,
			Resource: "storagemaps",
		}
	default:
		err = fmt.Errorf("resource type is not known")
	}

	return
}
