/*
Copyright © 2024 SUSE LLC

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

package helm

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/rancher/dartboard/internal/vendored"
)

const installAttempts = 3

// isTransient reports whether a helm error is a dropped API connection worth retrying.
func isTransient(errMsg string) bool {
	for _, s := range []string{"http2: client connection lost", "connection reset by peer", "unexpected EOF", "i/o timeout"} {
		if strings.Contains(errMsg, s) {
			return true
		}
	}

	return false
}

// operationInProgress is helm's error when the release's latest revision is stuck in a pending-* state.
const operationInProgress = "another operation (install/upgrade/rollback) is in progress"

// pendingRecovery returns the helm subcommand that clears a release stuck in status, or "" if it is not stuck.
func pendingRecovery(status string) string {
	switch status {
	case "pending-install":
		return "uninstall" // no earlier revision to roll back to
	case "pending-upgrade", "pending-rollback":
		return "rollback" // back to the previous revision
	}

	return ""
}

// recoverPending clears a pending-* release left by a helm process that died mid-operation (e.g. lost API
// connection), so the next install attempt is not rejected with operationInProgress.
// shortcut: assumes no other helm process is operating on the release, add a lock if deploys ever run concurrently.
func recoverPending(kubecfg, releaseName, namespace string) error {
	cmd := vendored.Command("helm", "--kubeconfig="+kubecfg, "status", releaseName, "--namespace="+namespace, "-o", "json")

	out, err := cmd.Output()
	if err != nil {
		return nil // release absent (or status unreadable): nothing to clear, let the retry report the real error
	}

	var release struct {
		Info struct {
			Status string `json:"status"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &release); err != nil {
		return fmt.Errorf("parse helm status of %q: %w", releaseName, err)
	}

	switch pendingRecovery(release.Info.Status) {
	case "uninstall":
		logrus.Warnf("helm release %q is stuck in %s, uninstalling before retry", releaseName, release.Info.Status)

		return UninstallIfPresent(kubecfg, releaseName, namespace)
	case "rollback":
		logrus.Warnf("helm release %q is stuck in %s, rolling back before retry", releaseName, release.Info.Status)

		cmd := vendored.Command("helm", "--kubeconfig="+kubecfg, "rollback", releaseName, "--namespace="+namespace)

		var errStream strings.Builder

		cmd.Stdout = os.Stdout
		cmd.Stderr = &errStream

		if err := cmd.Run(); err != nil {
			return fmt.Errorf("rollback of stuck helm release %q: %s", releaseName, strings.TrimSpace(errStream.String()))
		}
	}

	return nil
}

func Install(kubecfg, chartLocation, releaseName, namespace string, vals map[string]any, extraArgs ...string) error {
	args := []string{
		"--kubeconfig=" + kubecfg,
		"upgrade",
		"--install",
		"--namespace=" + namespace,
		releaseName,
		chartLocation,
		"--create-namespace",
	}

	if vals != nil {
		valueString := ""

		for k, v := range vals {
			jsonVal, err := json.Marshal(v)
			if err != nil {
				return err
			}

			valueString += k + "=" + string(jsonVal) + ","
		}

		args = append(args, "--set-json="+valueString)
	}

	args = append(args, extraArgs...)

	for attempt := 1; ; attempt++ {
		cmd := vendored.Command("helm", args...)

		var errStream strings.Builder

		cmd.Stdout = os.Stdout

		cmd.Stderr = &errStream
		if err := cmd.Run(); err != nil {
			errMsg := errStream.String()
			if attempt < installAttempts && (isTransient(errMsg) || strings.Contains(errMsg, operationInProgress)) {
				logrus.Warnf("helm install of %q failed (attempt %d/%d), retrying: %s", releaseName, attempt, installAttempts, strings.TrimSpace(errMsg))
				time.Sleep(10 * time.Second)

				// a dropped connection can leave the release pending, which would fail every retry
				if err := recoverPending(kubecfg, releaseName, namespace); err != nil {
					return fmt.Errorf("%v\n%w", errMsg, err)
				}

				continue
			}

			return fmt.Errorf("%v", errStream.String())
		}

		return nil
	}
}

// UninstallIfPresent removes a Helm release from the given namespace.
// If the release does not exist, it returns nil without error.
func UninstallIfPresent(kubecfg, releaseName, namespace string) error {
	args := []string{
		"--kubeconfig=" + kubecfg,
		"uninstall",
		releaseName,
		"--namespace=" + namespace,
	}

	cmd := vendored.Command("helm", args...)

	var errStream strings.Builder

	cmd.Stdout = os.Stdout

	cmd.Stderr = &errStream
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(strings.ToLower(errStream.String()))
		if strings.Contains(errMsg, "release: not found") || strings.Contains(errMsg, "release not loaded") {
			return nil
		}

		if errMsg == "" {
			return fmt.Errorf("failed to uninstall Helm release %q in namespace %q: %v", releaseName, namespace, err)
		}

		return fmt.Errorf("failed to uninstall Helm release %q in namespace %q: %s", releaseName, namespace, errMsg)
	}

	return nil
}

// DeployedChart returns the chart ("name-version") of a release in the given
// namespace, or "" if the release does not exist.
func DeployedChart(kubecfg, releaseName, namespace string) (string, error) {
	cmd := vendored.Command("helm", "--kubeconfig="+kubecfg, "list", "--namespace="+namespace,
		"--filter=^"+releaseName+"$", "--output=json")

	var out, errStream strings.Builder

	cmd.Stdout = &out
	cmd.Stderr = &errStream

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("helm list %q: %v: %s", releaseName, err, errStream.String())
	}

	var releases []struct {
		Chart string `json:"chart"`
	}
	if err := json.Unmarshal([]byte(out.String()), &releases); err != nil {
		return "", fmt.Errorf("parsing helm list output: %w", err)
	}

	if len(releases) == 0 {
		return "", nil
	}

	return releases[0].Chart, nil
}
