#
#
# Copyright © 2020-2025 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#      http://www.apache.org/licenses/LICENSE-2.0
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
#


integration_tests_path=./inttests
unit_test_paths= ./ ./api

.PHONY: mocks

all: unit-test int-test check gosec mocks

unit-test:
	@bash -c 'eval "$$(cd ../.. && tools/get-project-ci-params.sh gopowerstore)"; GITHUB_OUTPUT=/dev/null ../../.github/actions/go-code-tester/entrypoint.sh "$$CODE_COVERAGE_TARGET" "." "$$SKIP_LIST" "true" "$$SKIP_TEST" "$$RUN_TEST" "$$EXCLUDE_DIRECTORIES"'

int-test:
	source $(integration_tests_path)/GOPOWERSTORE_TEST.env \
	&& \
	go test -timeout 600s -shuffle=on -v -coverprofile=c.out -coverpkg github.com/dell/gopowerstore $(integration_tests_path)

gocover:
	go tool cover -html=c.out

check: mocks gosec
	gofmt -w ./.
	golint ./...
	go vet

mocks:
ifeq (, $(shell which mockery))
	go install github.com/vektra/mockery/v2@latest
	$(shell $(GOBIN)/mockery --all)
else
	mockery --all
endif
gosec:
ifeq (, $(shell which gosec))
	go install github.com/securego/gosec/v2/cmd/gosec@latest
	$(shell $(GOBIN)/gosec -quiet -log gosec.log -out=gosecresults.csv -fmt=csv ./...)
else
	$(shell gosec -quiet -log gosec.log -out=gosecresults.csv -fmt=csv ./...)
endif
	@echo "Logs are stored at gosec.log, Outputfile at gosecresults.csv"
