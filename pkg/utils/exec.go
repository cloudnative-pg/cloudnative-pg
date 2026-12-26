/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

// Package utils contains otherwise uncategorized kubernetes
// relative functions
package utils

// Look here: https://github.com/kubernetes/kubernetes/blob/release-1.17/test/e2e/framework/exec_util.go
// also here: https://github.com/kubernetes-client/python/blob/master/examples/pod_exec.py //wokeignore:rule=master

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/avast/retry-go/v5"
	"github.com/cloudnative-pg/machinery/pkg/log"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/streaming/pkg/httpstream"
)

const (
	execRetryAttempts = 3
	execRetryDelay    = 2 * time.Second
)

// ErrorContainerNotFound is raised when an Exec call is invoked against
// a non existing container
var ErrorContainerNotFound = fmt.Errorf("container not found")

// isRetryableExecError returns true for transient infrastructure errors
func isRetryableExecError(err error) bool {
	if err == nil {
		return false
	}

	// The attempt timeout expired while streaming: the command may have
	// started, so running it again is not safe
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}

	// The API server, or a load balancer in front of it, closed the connection
	// during the TLS handshake: the command was never sent. A connection lost
	// later gives io.ErrUnexpectedEOF or a WebSocket close error, and the
	// command may have started by then
	if errors.Is(err, io.EOF) {
		return true
	}

	errStr := strings.ToLower(err.Error())

	// Kubernetes API proxy errors (common in AKS)
	if strings.Contains(errStr, "proxy error") ||
		strings.Contains(errStr, "error dialing backend") {
		return true
	}

	// HTTP 500 errors from API server
	if strings.Contains(errStr, "500 internal server error") ||
		strings.Contains(errStr, "internal error occurred") {
		return true
	}

	// Network connectivity issues
	if strings.Contains(errStr, "connection refused") ||
		strings.Contains(errStr, "connection reset") ||
		strings.Contains(errStr, "i/o timeout") ||
		strings.Contains(errStr, "tls handshake timeout") ||
		strings.Contains(errStr, "dial tcp") {
		return true
	}

	// Kubernetes API errors that are typically transient
	if apierrors.IsInternalError(err) ||
		apierrors.IsServerTimeout(err) ||
		apierrors.IsTimeout(err) ||
		apierrors.IsServiceUnavailable(err) ||
		apierrors.IsTooManyRequests(err) {
		return true
	}

	return false
}

// ExecCommand executes a command inside the pod, automatically retrying
// transient errors like proxy failures or network issues. The timeout, when
// set, applies to each attempt.
func ExecCommand(
	ctx context.Context,
	client kubernetes.Interface,
	config *rest.Config,
	pod corev1.Pod,
	containerName string,
	timeout *time.Duration,
	command ...string,
) (string, string, error) {
	contextLogger := log.FromContext(ctx).WithValues(
		"pod", pod.Name,
		"namespace", pod.Namespace,
		"container", containerName,
	)

	if !PodSpecHasContainer(&pod.Spec, containerName) {
		return "", "", ErrorContainerNotFound
	}

	var stdout, stderr string
	var execErr error

	_ = retry.New(
		retry.Attempts(execRetryAttempts),
		retry.Delay(execRetryDelay),
		retry.DelayType(retry.BackOffDelay),
		retry.Context(ctx),
		retry.LastErrorOnly(true),
		retry.OnRetry(func(n uint, err error) {
			contextLogger.Info("Retrying kubectl exec",
				"attempt", n+1,
				"error", err.Error(),
			)
		}),
	).Do(
		func() error {
			// The timeout applies to each attempt, so that a transient
			// failure does not consume the budget of the following ones
			attemptCtx := ctx
			if timeout != nil {
				var cancel context.CancelFunc
				attemptCtx, cancel = context.WithTimeout(ctx, *timeout)
				defer cancel()
			}

			stdout, stderr, execErr = execCommandOnce(
				attemptCtx, client, config, pod,
				containerName, timeout, command...,
			)

			// Don't retry if the caller's context was cancelled or timed out
			if ctx.Err() != nil {
				return retry.Unrecoverable(execErr)
			}

			if execErr != nil && isRetryableExecError(execErr) {
				return execErr
			}

			// Either success or non-retryable error
			if execErr != nil {
				return retry.Unrecoverable(execErr)
			}

			return nil
		},
	)

	// Return the execution result. If retry failed, err will be non-nil and
	// execErr contains the actual error from the last execution attempt
	return stdout, stderr, execErr
}

// shouldFallbackToSPDY reports whether a failed WebSocket streaming attempt
// should be retried over SPDY. This mirrors kubectl's own fallback predicate:
// a WebSocket upgrade failure (e.g. an API server or container runtime that
// does not support the V5 WebSocket subprotocol, as on some OpenShift
// versions) is wrapped as an httpstream.UpgradeFailureError, and an HTTPS
// proxy dial failure is detected separately. Both indicate the connection was
// never established over WebSocket and is safe to retry over SPDY.
func shouldFallbackToSPDY(err error) bool {
	return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
}

// PodSpecContainerNames returns the names of every container (init, then
// regular) defined in spec.
func PodSpecContainerNames(spec *corev1.PodSpec) []string {
	names := make([]string, 0, len(spec.InitContainers)+len(spec.Containers))
	for _, cr := range spec.InitContainers {
		names = append(names, cr.Name)
	}
	for _, cr := range spec.Containers {
		names = append(names, cr.Name)
	}
	return names
}

// PodSpecHasContainer reports whether spec defines a container (regular or
// init) with the given name.
func PodSpecHasContainer(spec *corev1.PodSpec, containerName string) bool {
	return slices.Contains(PodSpecContainerNames(spec), containerName)
}

// execCommandOnce performs a single kubectl exec operation without retries
func execCommandOnce(
	ctx context.Context,
	client kubernetes.Interface,
	config *rest.Config,
	pod corev1.Pod,
	containerName string,
	timeout *time.Duration,
	command ...string,
) (string, string, error) {
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(pod.Name).
		Namespace(pod.Namespace).
		SubResource("exec").
		Param("container", containerName)

	newConfig := *config // local copy avoids modifying the passed config arg
	if timeout != nil {
		req.Timeout(*timeout)
		newConfig.Timeout = *timeout
	}

	req.VersionedParams(&corev1.PodExecOptions{
		Container: containerName,
		Command:   command,
		Stdout:    true,
		Stderr:    true,
	}, scheme.ParameterCodec)

	wsExecutor, err := remotecommand.NewWebSocketExecutor(&newConfig, "POST", req.URL().String())
	if err != nil {
		return "", "", err
	}
	spdyExecutor, err := remotecommand.NewSPDYExecutor(&newConfig, "POST", req.URL())
	if err != nil {
		return "", "", err
	}
	executor, err := remotecommand.NewFallbackExecutor(wsExecutor, spdyExecutor, shouldFallbackToSPDY)
	if err != nil {
		return "", "", err
	}

	var stdout, stderr bytes.Buffer
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		retErr := fmt.Errorf("cmd: %s\nerror: %w\nstdErr: %v", command, err, stderr.String())
		return stdout.String(), stderr.String(), retErr
	}

	return stdout.String(), stderr.String(), nil
}
