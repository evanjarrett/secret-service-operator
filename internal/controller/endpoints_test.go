/*
Copyright 2025.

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

package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/evanjarrett/secret-service-operator/api/v1"
)

var _ = Describe("SecretService endpoints", func() {
	var (
		ctx        context.Context
		ns         string
		owner      *appsv1.SecretService
		secret     *corev1.Secret
		reconciler *SecretServiceReconciler
	)

	reconcileOnce := func() (ctrl.Result, error) {
		return reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(owner)})
	}
	setSecret := func(data map[string]string) {
		secret.Data = nil
		secret.StringData = data
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
	}
	addresses := func(name string) []string {
		slice := &discoveryv1.EndpointSlice{}
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, slice); err != nil {
			return nil
		}
		var out []string
		for _, endpoint := range slice.Endpoints {
			out = append(out, endpoint.Addresses...)
		}
		return out
	}
	servicePort := func() int32 {
		service := &corev1.Service{}
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "app"}, service); err != nil {
			return 0
		}
		return service.Spec.Ports[0].Port
	}

	BeforeEach(func() {
		ctx = context.Background()
		namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "test-"}}
		Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
		ns = namespace.Name

		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "endpoints", Namespace: ns},
			StringData: map[string]string{"app": "192.0.2.1:80"},
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		owner = &appsv1.SecretService{
			ObjectMeta: metav1.ObjectMeta{Name: "owner", Namespace: ns},
			Spec:       appsv1.SecretServiceSpec{SecretName: "endpoints"},
		}
		Expect(k8sClient.Create(ctx, owner)).To(Succeed())
		reconciler = &SecretServiceReconciler{Client: k8sClient, Scheme: scheme.Scheme}
	})

	It("applies changed addresses and ports, and then stops writing", func() {
		_, err := reconcileOnce()
		Expect(err).NotTo(HaveOccurred())
		Expect(addresses("app")).To(Equal([]string{"192.0.2.1"}))
		Expect(servicePort()).To(Equal(int32(80)))

		setSecret(map[string]string{"app": "192.0.2.2,192.0.2.3:8043"})
		_, err = reconcileOnce()
		Expect(err).NotTo(HaveOccurred())
		Expect(addresses("app")).To(Equal([]string{"192.0.2.2", "192.0.2.3"}))
		Expect(servicePort()).To(Equal(int32(8043)))

		service, slice := &corev1.Service{}, &discoveryv1.EndpointSlice{}
		key := client.ObjectKey{Namespace: ns, Name: "app"}
		Expect(k8sClient.Get(ctx, key, service)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, slice)).To(Succeed())
		serviceVersion, sliceVersion := service.ResourceVersion, slice.ResourceVersion
		_, err = reconcileOnce()
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, service)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, slice)).To(Succeed())
		Expect(service.ResourceVersion).To(Equal(serviceVersion))
		Expect(slice.ResourceVersion).To(Equal(sliceVersion))
	})

	It("keeps the last valid address and still handles other keys", func() {
		_, err := reconcileOnce()
		Expect(err).NotTo(HaveOccurred())

		setSecret(map[string]string{"app": "192.0.2.9,bad:80", "other": "192.0.2.5:81", "Bad_Name": "192.0.2.6:82"})
		_, err = reconcileOnce()
		Expect(err).To(MatchError(ContainSubstring("Bad_Name")))
		Expect(err.Error()).NotTo(ContainSubstring("192.0.2"))
		Expect(addresses("app")).To(Equal([]string{"192.0.2.1"}))
		Expect(addresses("other")).To(Equal([]string{"192.0.2.5"}))
	})

	It("deletes only stale slices that it owns", func() {
		newSlice := func(name, service string, owned bool) {
			slice := &discoveryv1.EndpointSlice{
				ObjectMeta: metav1.ObjectMeta{
					Name: name, Namespace: ns, Labels: map[string]string{discoveryv1.LabelServiceName: service},
				},
				AddressType: discoveryv1.AddressTypeIPv4,
				Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"192.0.2.99"}}},
			}
			if owned {
				Expect(controllerutil.SetControllerReference(owner, slice, scheme.Scheme)).To(Succeed())
			}
			Expect(k8sClient.Create(ctx, slice)).To(Succeed())
		}
		newSlice("app-1a2b3c4d", "app", true)
		newSlice("app-foreign", "app", false)
		newSlice("elsewhere-1a2b3c4d", "elsewhere", true)

		_, err := reconcileOnce()
		Expect(err).NotTo(HaveOccurred())

		list := &discoveryv1.EndpointSliceList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(ns))).To(Succeed())
		names := make([]string, 0, len(list.Items))
		for _, slice := range list.Items {
			names = append(names, slice.Name)
		}
		Expect(names).To(ConsistOf("app", "app-foreign", "elsewhere-1a2b3c4d"))
	})

	It("leaves objects it does not own alone until they are removed", func() {
		foreign := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns},
			Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "https", Port: 8443}}},
		}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())

		result, err := reconcileOnce()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(conflictRetryInterval))
		Expect(servicePort()).To(Equal(int32(8443)))
		Expect(addresses("app")).To(BeEmpty())

		Expect(k8sClient.Delete(ctx, foreign)).To(Succeed())
		result, err = reconcileOnce()
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())
		Expect(servicePort()).To(Equal(int32(80)))
	})

	It("reacts to secret changes and to drift when run by a manager", func() {
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme: scheme.Scheme, Metrics: metricsserver.Options{BindAddress: "0"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect((&SecretServiceReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme()}).
			SetupWithManager(mgr)).To(Succeed())

		mgrCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(mgrCtx) }()
		DeferCleanup(func() {
			stop()
			Eventually(done, 10*time.Second).Should(Receive(BeNil()))
		})

		current := func() []string { return addresses("app") }
		Eventually(current, 10*time.Second).Should(Equal([]string{"192.0.2.1"}))
		setSecret(map[string]string{"app": "192.0.2.7:80"})
		Eventually(current, 10*time.Second).Should(Equal([]string{"192.0.2.7"}))

		Expect(k8sClient.Delete(ctx, &discoveryv1.EndpointSlice{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns},
		})).To(Succeed())
		Eventually(current, 10*time.Second).Should(Equal([]string{"192.0.2.7"}))
	})
})
