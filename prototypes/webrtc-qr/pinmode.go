// Code generated for the phase 0 prototype. DO NOT EDIT.

package main

// PIN mode has no QR code to carry the server's fingerprint, so every
// prototype server uses this fixed certificate and the test page knows its
// fingerprint. Its private key is public on purpose: in PIN mode, protection
// against interception comes only from the 6-digit comparison code.
const pinModePEM = `-----BEGIN PRIVATE KEY-----
MIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQgWgkyDk7h6pMkGBkX
zLyTVbqK3uzkbm1csXvnjxVxKDKhRANCAATsL5GlaO9R4+kidIa3vBAYClN5m+WO
kLyU0pqyXeXSy2BzoFTHp7gAZzjpKBqASIGCBkrhnIZjHG7Ea4ICxqWb
-----END PRIVATE KEY-----
-----BEGIN CERTIFICATE-----
MIIBKzCB0aADAgECAgEBMAoGCCqGSM49BAMCMB8xHTAbBgNVBAMTFGNoZWVzZWJv
YXJkLXBpbi1tb2RlMB4XDTI2MDEwMTAwMDAwMFoXDTM2MDEwMTAwMDAwMFowHzEd
MBsGA1UEAxMUY2hlZXNlYm9hcmQtcGluLW1vZGUwWTATBgcqhkjOPQIBBggqhkjO
PQMBBwNCAATsL5GlaO9R4+kidIa3vBAYClN5m+WOkLyU0pqyXeXSy2BzoFTHp7gA
ZzjpKBqASIGCBkrhnIZjHG7Ea4ICxqWbMAoGCCqGSM49BAMCA0kAMEYCIQCvsnFf
c30q0o1eijCSLrZ/ulm8spRTvcnfD1E6M/5ZBAIhAPyEIfgL+54yPWKXU7l31bTP
eQEiWUzUaN3hwAx/hwyV
-----END CERTIFICATE-----`

// pinModeFingerprint is the SHA-256 of the certificate above.
const pinModeFingerprint = "f436e665c5b7d58a78d9369bbdaa8d679dad8ceed63235351b845e871c4fefa3"
