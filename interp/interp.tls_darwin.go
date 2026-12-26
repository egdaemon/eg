//go:build darwin

package interp

// macos ships an empty /etc/ssl/certs and keeps its bundle at /etc/ssl/cert.pem.
const hostsslcertdir = "/etc/ssl"
