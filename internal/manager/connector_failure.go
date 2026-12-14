package manager

import "errors"

type connectorFailureCode string

const (
	enrollmentRequired  connectorFailureCode = "enrollment_required"
	enrollmentFailed    connectorFailureCode = "enrollment_failed"
	listenerUnavailable connectorFailureCode = "listener_unavailable"
	tunnelNotReady      connectorFailureCode = "tunnel_not_ready"
	agentUnavailable    connectorFailureCode = "agent_unavailable"
	settingsInvalid     connectorFailureCode = "settings_invalid"
)

type connectorFailure struct {
	code  connectorFailureCode
	cause error
}

func (e *connectorFailure) Error() string { return e.cause.Error() }
func (e *connectorFailure) Unwrap() error { return e.cause }

func withConnectorFailure(code connectorFailureCode, err error) error {
	return &connectorFailure{code: code, cause: err}
}

func (r *Runtime) recordConnectorFailure(id string, err error) {
	code := "connector_change_failed"
	message := "Connector could not apply the requested change"
	var failure *connectorFailure
	if errors.As(err, &failure) {
		// Store only allowlisted text, never the cause or anything from settings.
		switch failure.code {
		case enrollmentRequired:
			code, message = string(enrollmentRequired), "Supply a Tailscale enrollment key for a new identity"
		case enrollmentFailed:
			code, message = string(enrollmentFailed), "Check the Tailscale enrollment key, network access, and expected tailnet"
		case listenerUnavailable:
			code, message = string(listenerUnavailable), "Could not open a listener; check for a port conflict"
		case tunnelNotReady:
			code, message = string(tunnelNotReady), "Cloudflare tunnel is not ready; check cloudflared, runtime storage, token, and network access"
		case agentUnavailable:
			code, message = string(agentUnavailable), "Restricted agent could not apply the change; check the agent socket and worker configuration"
		case settingsInvalid:
			code, message = string(settingsInvalid), "Connector settings are invalid; review the connector and its routes"
		}
	}
	r.record(id, code, "error", message, "")
}
