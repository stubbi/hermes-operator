package controller

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
	hermeswebhook "github.com/paperclipinc/hermes-operator/internal/webhook"
)

// Every manifest under examples/ must be accepted by the API server with strict
// field validation, which is what `kubectl apply` asks for, and by the
// validating webhooks. It must also pin the agent image this repository
// publishes.
var _ = Describe("examples", func() {
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "*", "*.yaml"))
	if err != nil || len(files) == 0 {
		panic("no manifests found under examples/")
	}

	for _, file := range files {
		It("accepts "+filepath.ToSlash(file[len("../../"):]), func() {
			raw, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())

			decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
			for {
				obj := &unstructured.Unstructured{}
				err := decoder.Decode(obj)
				if errors.Is(err, io.EOF) {
					break
				}
				Expect(err).NotTo(HaveOccurred())
				// Flux and core objects are not ours to validate.
				if obj.GroupVersionKind().Group != hermesv1.GroupVersion.Group {
					continue
				}
				if obj.GetKind() != "HermesClusterDefaults" {
					obj.SetNamespace("default")
				}

				Expect(k8sClient.Create(ctx, obj, client.DryRunAll, client.FieldValidation("Strict"))).To(Succeed())
				expectWebhookAccepts(obj)
				expectPublishedAgentImage(raw)
			}
		})
	}
})

func expectWebhookAccepts(obj *unstructured.Unstructured) {
	GinkgoHelper()
	switch obj.GetKind() {
	case "HermesInstance":
		inst := &hermesv1.HermesInstance{}
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, inst)).To(Succeed())
		_, err := (&hermeswebhook.HermesInstanceValidator{Client: k8sClient}).ValidateCreate(ctx, inst)
		Expect(err).NotTo(HaveOccurred())
	case "HermesClusterDefaults":
		hcd := &hermesv1.HermesClusterDefaults{}
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, hcd)).To(Succeed())
		_, err := (&hermeswebhook.HermesClusterDefaultsValidator{}).ValidateCreate(ctx, hcd)
		Expect(err).NotTo(HaveOccurred())
	}
}

var (
	agentTagInDockerfile = regexp.MustCompile(`(?m)^ARG HERMES_VERSION=(\S+)$`)
	agentTagInExample    = regexp.MustCompile(`hermes-agent(?::|\n\s+tag: ")([^"\s]+)`)
)

func expectPublishedAgentImage(manifest []byte) {
	GinkgoHelper()
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "images", "hermes-agent", "Dockerfile"))
	Expect(err).NotTo(HaveOccurred())
	published := agentTagInDockerfile.FindSubmatch(dockerfile)
	Expect(published).To(HaveLen(2))

	tags := agentTagInExample.FindAllSubmatch(manifest, -1)
	Expect(tags).NotTo(BeEmpty())
	for _, tag := range tags {
		Expect(string(tag[1])).To(Equal(string(published[1])))
	}
}
