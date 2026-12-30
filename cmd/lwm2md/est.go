package main

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"time"

	"github.com/fiumaralabs/lwm2m/apiv1"
	"github.com/fiumaralabs/lwm2m/security/est"
	"github.com/fiumaralabs/lwm2m/selector"
	"github.com/fiumaralabs/lwm2m/server"
	"github.com/fiumaralabs/lwm2m/store"
	"github.com/fiumaralabs/lwm2m/store/sqlite"
	"github.com/fiumaralabs/lwm2m/transport/coap"
	piondtls "github.com/pion/dtls/v4"
	"github.com/plgd-dev/go-coap/v3/message"
	"github.com/plgd-dev/go-coap/v3/message/codes"
	"github.com/plgd-dev/go-coap/v3/mux"
)

func daemonESTConfigs(devices store.Devices) apiv1.ESTConfigStore {
	if durable, ok := devices.(*sqlite.Devices); ok {
		return durable.ESTConfigs()
	}
	if durable, ok := devices.(*postgresDevices); ok {
		return durable.db.ESTConfigs()
	}
	return apiv1.NewMemoryESTConfigStore()
}

func estCertificateModes(certPath, keyPath string, devices store.Devices, configs apiv1.ESTConfigStore) (coap.CertificateModes, error) {
	if keyPath == "" {
		return coap.CertificateModes{}, nil
	}
	if certPath == "" {
		return coap.CertificateModes{}, errors.New("server-key requires server-certificate")
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return coap.CertificateModes{}, err
	}
	return coap.CertificateModes{Certificates: []tls.Certificate{pair}, DynamicClientCAs: func(endpoint string) *x509.CertPool {
		var cfg apiv1.ESTConfig
		var ok bool
		if err := catchStorePanic(func() { cfg, ok = configs.Get("default") }); err != nil || !ok || !cfg.Enabled {
			return nil
		}
		device, err := devices.Get("default", endpoint)
		if err != nil {
			return nil
		}
		match, err := selector.Parse(cfg.Selector)
		if err != nil || !match.Matches(device.Labels) {
			return nil
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.Certificate)) {
			return nil
		}
		return pool
	}}, nil
}

// The daemon's DTLS security store is currently bound to the default tenant.
func mountEST(binding *coap.Binding, srv *server.Server, devices store.Devices, configs apiv1.ESTConfigStore) error {
	h := mux.HandlerFunc(func(w mux.ResponseWriter, m *mux.Message) {
		reject := func(code codes.Code) { _ = w.SetResponse(code, message.TextPlain, nil) }
		conn, ok := w.Conn().NetConn().(interface{ ConnectionState() (piondtls.State, bool) })
		if !ok {
			reject(codes.Unauthorized)
			return
		}
		state, ok := conn.ConnectionState()
		if !ok {
			reject(codes.Unauthorized)
			return
		}
		identity := string(state.IdentityHint)
		endpoint := ""
		if identity != "" {
			if security, found := srv.Security().ByPSKIdentity(identity); found {
				endpoint = security.Endpoint
			}
		} else if len(state.PeerCertificates) > 0 {
			cert, err := x509.ParseCertificate(state.PeerCertificates[0])
			if err == nil {
				endpoint = cert.Subject.CommonName
			}
		}
		if endpoint == "" {
			reject(codes.Forbidden)
			return
		}
		device, err := devices.Get("default", endpoint)
		if err != nil {
			reject(codes.Forbidden)
			return
		}
		var cfg apiv1.ESTConfig
		if err := catchStorePanic(func() { cfg, ok = configs.Get("default") }); err != nil {
			reject(codes.ServiceUnavailable)
			return
		}
		if !ok || !cfg.Enabled {
			reject(codes.Forbidden)
			return
		}
		match, err := selector.Parse(cfg.Selector)
		if err != nil || !match.Matches(device.Labels) {
			reject(codes.Forbidden)
			return
		}
		pair, err := tls.X509KeyPair([]byte(cfg.Certificate), []byte(cfg.PrivateKey))
		if err != nil || len(pair.Certificate) != 1 {
			reject(codes.InternalServerError)
			return
		}
		cert, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil || !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 || cfg.ValidityDays < 1 || cfg.ValidityDays > 3650 {
			reject(codes.InternalServerError)
			return
		}
		key, ok := pair.PrivateKey.(crypto.Signer)
		if !ok {
			reject(codes.InternalServerError)
			return
		}
		s := est.Server{CA: &est.CA{Cert: cert, Key: key, Validity: time.Duration(cfg.ValidityDays) * 24 * time.Hour}, Authorize: func(id est.Identity, csr *x509.CertificateRequest) error {
			if identity == "" || id.PSKIdentity != identity || csr.Subject.CommonName != device.Endpoint || len(csr.DNSNames) > 0 || len(csr.EmailAddresses) > 0 || len(csr.IPAddresses) > 0 || len(csr.URIs) > 0 {
				return errors.New("CSR identity does not match endpoint")
			}
			return nil
		}}
		router := mux.NewRouter()
		if err := s.Mount(router); err != nil {
			reject(codes.InternalServerError)
			return
		}
		router.ServeCOAP(w, m)
	})
	for _, p := range []string{est.Root + "/crts", est.Root + "/sen", est.Root + "/sren"} {
		if err := binding.MountDTLS(p, h); err != nil {
			return err
		}
	}
	return nil
}
