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
	return apiv1.NewMemoryESTConfigStore()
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
		if !ok || len(state.IdentityHint) == 0 {
			reject(codes.Unauthorized)
			return
		}
		identity := string(state.IdentityHint)
		security, ok := srv.Security().ByPSKIdentity(identity)
		if !ok {
			reject(codes.Forbidden)
			return
		}
		device, err := devices.Get("default", security.Endpoint)
		if err != nil {
			reject(codes.Forbidden)
			return
		}
		cfg, ok := configs.Get("default")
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
			if id.PSKIdentity != identity || csr.Subject.CommonName != device.Endpoint || len(csr.DNSNames) > 0 || len(csr.EmailAddresses) > 0 || len(csr.IPAddresses) > 0 || len(csr.URIs) > 0 {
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
	for _, p := range []string{est.Root + "/crts", est.Root + "/sen"} {
		if err := binding.MountDTLS(p, h); err != nil {
			return err
		}
	}
	return nil
}
