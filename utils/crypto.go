package utils

import (
	"crypto/x509"
	"encoding/pem"

	errors "github.com/go-errors/errors"
)

func ParseX509CertFromPemStr(pem_str []byte) (*x509.Certificate, error) {
	for {
		block, rest := pem.Decode(pem_str)
		if block == nil {
			return nil, errors.New("Unable to parse PEM")
		}

		if block.Type == "CERTIFICATE" {
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, errors.Wrap(err, 0)
			}

			return cert, nil
		}
		pem_str = rest
	}
}
