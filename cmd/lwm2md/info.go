package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

type daemonInfo struct {
	jwt              *apiv1.JWTValidator
	firmware         apiv1.FirmwareStore
	firmwareBaseURIs map[string]string
	endpoints        map[string]map[string]string
	certificate      string
	certificateLeaf  *x509.Certificate
	est              bool
	oscore           bool
	invalidateOSCORE func(string)
	// Caps of the in-memory event log; zero selects the defaults.
	eventLogMaxEvents, eventLogMaxBytes int
}

func firmwareOrigins(udpEnabled, dtlsEnabled bool, udpBind, dtlsBind, udpURI, dtlsURI string) (map[string]string, error) {
	origins := make(map[string]string)
	for _, ep := range []struct {
		scheme, bind, uri string
		enabled           bool
	}{
		{"coap", udpBind, udpURI, udpEnabled}, {"coaps", dtlsBind, dtlsURI, dtlsEnabled},
	} {
		if ep.uri == "" {
			host, port, err := net.SplitHostPort(ep.bind)
			if err == nil && host != "" && port != "0" && port != "" {
				ip := net.ParseIP(host)
				if ip == nil || !ip.IsUnspecified() {
					ep.uri = ep.scheme + "://" + ep.bind
				}
			}
		}
		if ep.uri == "" {
			continue
		}
		u, err := url.Parse(ep.uri)
		if err != nil || u.Scheme != ep.scheme || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Host, "*") || (net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsUnspecified()) {
			return nil, fmt.Errorf("invalid advertise-fw-%s URI", ep.scheme)
		}
		if ep.enabled && ep.bind != "" {
			origins[ep.scheme] = ep.uri
		}
	}
	return origins, nil
}

func advertisedInfo(coapBind, coapsBind, coapURI, coapsURI, certificatePath string) (daemonInfo, error) {
	info := daemonInfo{endpoints: map[string]map[string]string{}}
	server := map[string]string{}
	for _, endpoint := range []struct{ scheme, bind, uri string }{{"coap", coapBind, coapURI}, {"coaps", coapsBind, coapsURI}} {
		if endpoint.uri == "" {
			continue
		}
		u, err := url.Parse(endpoint.uri)
		if err != nil || u.Scheme != endpoint.scheme || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Host, "*") {
			return info, fmt.Errorf("invalid advertise-%s URI", endpoint.scheme)
		}
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() {
			return info, fmt.Errorf("invalid advertise-%s URI", endpoint.scheme)
		}
		if endpoint.bind != "" {
			server[endpoint.scheme] = endpoint.uri
		}
	}
	if len(server) != 0 {
		info.endpoints["server"] = server
	}
	if certificatePath == "" {
		return info, nil
	}
	data, err := os.ReadFile(certificatePath)
	if err != nil {
		return info, fmt.Errorf("cannot read public server certificate: %w", err)
	}
	rest := bytes.TrimSpace(data)
	count := 0
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) {
			return info, fmt.Errorf("server certificate file must contain only PEM certificates")
		}
		block, remaining := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return info, fmt.Errorf("invalid server certificate PEM")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return info, fmt.Errorf("invalid server certificate")
		}
		if count == 0 {
			info.certificateLeaf = cert
		}
		count++
		rest = bytes.TrimSpace(remaining)
	}
	if count == 0 {
		return info, fmt.Errorf("server certificate file is empty")
	}
	info.certificate = string(data)
	return info, nil
}
