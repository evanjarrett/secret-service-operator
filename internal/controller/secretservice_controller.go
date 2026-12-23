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
	stderrors "errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/evanjarrett/secret-service-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	portName              = "http"
	conflictRetryInterval = time.Minute
)

// errNotOwned means an object we want to write exists but belongs to something else.
var errNotOwned = stderrors.New("object exists and is not controlled by this SecretService")

// SecretServiceReconciler reconciles a SecretService object
type SecretServiceReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=apps.j5t.io,resources=secretservices,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps.j5t.io,resources=secretservices/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=apps.j5t.io,resources=secretservices/finalizers,verbs=update

// Reconcile creates and updates a Service and an EndpointSlice for every key in the Secret
// that the SecretService names.
func (r *SecretServiceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Get the SecretService object
	instance := &appsv1.SecretService{}
	if err := r.Get(ctx, req.NamespacedName, instance); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil // Don't requeue if the object is gone
		}
		return ctrl.Result{}, err
	}

	// Get the Secret
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: instance.Spec.SecretName, Namespace: instance.Namespace}, secret); err != nil {
		if errors.IsNotFound(err) {
			// If the secret doesn't exist, requeue after a delay
			logger.Error(err, "Secret not found", "secretName", instance.Spec.SecretName)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	var errs []error
	conflict := false
	for serviceName, value := range secret.Data {
		endpoint, err := parseEndpoint(string(value))
		if err != nil {
			// Never log the value: it comes from a Secret.
			logger.Info("Skipping secret key with invalid value", "key", serviceName, "reason", err.Error())
			continue
		}

		// One bad key must not keep the others from being updated.
		if err := r.reconcileEndpoint(ctx, instance, serviceName, endpoint); stderrors.Is(err, errNotOwned) {
			logger.Info("Skipping secret key, an object with that name is not managed by this SecretService",
				"key", serviceName)
			conflict = true
		} else if err != nil {
			errs = append(errs, fmt.Errorf("reconciling key %q: %w", serviceName, err))
		}
	}

	if err := stderrors.Join(errs...); err != nil {
		return ctrl.Result{}, err
	}
	if conflict {
		// Objects we don't own are not watched, so check again later in case they are removed.
		return ctrl.Result{RequeueAfter: conflictRetryInterval}, nil
	}
	return ctrl.Result{}, nil
}

// reconcileEndpoint makes the Service and EndpointSlice called name match endpoint, then
// removes any other EndpointSlices this SecretService owns for that Service.
func (r *SecretServiceReconciler) reconcileEndpoint(
	ctx context.Context, owner *appsv1.SecretService, name string, endpoint endpointValue,
) error {
	meta := metav1.ObjectMeta{Name: name, Namespace: owner.Namespace}

	service := &corev1.Service{ObjectMeta: meta}
	if err := r.createOrUpdate(ctx, service, owner, func() {
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.Ports = []corev1.ServicePort{{
			Name:       portName,
			Port:       endpoint.port,
			TargetPort: intstr.FromInt32(endpoint.port),
			Protocol:   corev1.ProtocolTCP,
		}}
	}); err != nil {
		return err
	}

	slice := &discoveryv1.EndpointSlice{ObjectMeta: meta}
	if err := r.createOrUpdate(ctx, slice, owner, func() {
		if slice.Labels == nil {
			slice.Labels = map[string]string{}
		}
		slice.Labels[discoveryv1.LabelServiceName] = name // Associates the slice with the Service
		slice.AddressType = discoveryv1.AddressTypeIPv4

		// One endpoint per address: consumers only use the first address of an endpoint.
		slice.Endpoints = make([]discoveryv1.Endpoint, 0, len(endpoint.addresses))
		for _, address := range endpoint.addresses {
			slice.Endpoints = append(slice.Endpoints, discoveryv1.Endpoint{
				Addresses:  []string{address},
				Conditions: discoveryv1.EndpointConditions{Ready: ptr.To(true)},
			})
		}
		slice.Ports = []discoveryv1.EndpointPort{{
			Name:     ptr.To(portName),
			Port:     ptr.To(endpoint.port),
			Protocol: ptr.To(corev1.ProtocolTCP),
		}}
	}); err != nil {
		return err
	}

	return r.deleteStaleSlices(ctx, owner, name)
}

// deleteStaleSlices removes the randomly named EndpointSlices that older versions
// created. They still receive traffic, and would keep sending it to old addresses.
func (r *SecretServiceReconciler) deleteStaleSlices(
	ctx context.Context, owner *appsv1.SecretService, serviceName string,
) error {
	list := &discoveryv1.EndpointSliceList{}
	if err := r.List(ctx, list, client.InNamespace(owner.Namespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: serviceName}); err != nil {
		return err
	}

	for i := range list.Items {
		slice := &list.Items[i]
		if slice.Name == serviceName || !metav1.IsControlledBy(slice, owner) {
			continue
		}
		if err := r.Delete(ctx, slice); client.IgnoreNotFound(err) != nil {
			return err
		}
		log.FromContext(ctx).Info("Deleted stale EndpointSlice", "object", client.ObjectKeyFromObject(slice))
	}
	return nil
}

// createOrUpdate loads obj, applies mutate on top of the live state and writes the result if
// anything changed. It returns errNotOwned, without writing, if obj exists but is not
// controlled by owner.
func (r *SecretServiceReconciler) createOrUpdate(
	ctx context.Context, obj client.Object, owner *appsv1.SecretService, mutate func(),
) error {
	result, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
		if obj.GetResourceVersion() != "" && !metav1.IsControlledBy(obj, owner) {
			return errNotOwned
		}
		mutate()
		return controllerutil.SetControllerReference(owner, obj, r.Scheme)
	})
	if err != nil {
		return err
	}
	if result != controllerutil.OperationResultNone {
		log.FromContext(ctx).Info("Applied resource",
			"kind", fmt.Sprintf("%T", obj), "object", client.ObjectKeyFromObject(obj), "result", result)
	}
	return nil
}

// secretServicesForSecret returns a request for every SecretService that uses the given Secret.
func (r *SecretServiceReconciler) secretServicesForSecret(ctx context.Context, secret client.Object) []reconcile.Request {
	list := &appsv1.SecretServiceList{}
	if err := r.List(ctx, list, client.InNamespace(secret.GetNamespace())); err != nil {
		log.FromContext(ctx).Error(err, "Listing SecretServices for a changed Secret")
		return nil
	}

	var requests []reconcile.Request
	for i := range list.Items {
		if list.Items[i].Spec.SecretName == secret.GetName() {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
	}
	return requests
}

// SetupWithManager sets up the controller with the Manager.
func (r *SecretServiceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&appsv1.SecretService{}).
		Owns(&corev1.Service{}).
		Owns(&discoveryv1.EndpointSlice{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.secretServicesForSecret)).
		Complete(r)
}
