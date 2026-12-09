package outbound

import (
	"net"
	"net/smtp"
)

// Dialer returns the TCP dialer of a connection that the policy does not
// wrap in TLS itself, such as an SMTP session before STARTTLS. The session's
// TLS comes from ClientTLSConfig.
func (p *Policy) Dialer() *net.Dialer { return &net.Dialer{} }

// NewSMTPClient starts an SMTP session over conn with the relay host, as
// smtp.NewClient does. Notification email takes its STARTTLS configuration
// from ClientTLSConfig on the smtp surface.
//
// Spec: §13.12 (Notification email)
func (p *Policy) NewSMTPClient(conn net.Conn, host string) (*smtp.Client, error) {
	return smtp.NewClient(conn, host)
}
