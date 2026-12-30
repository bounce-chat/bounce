package dsa

// Algorithm is a stateless digital signature algorithm with domain-separation context support.
type Algorithm interface {
	Name() string
	PublicKeySize() int
	PrivateKeySize() int
	SignatureSize() int
	GenerateKey() (publicKey, privateKey []byte, err error)
	ValidPublicKey(publicKey []byte) bool
	ValidPrivateKey(privateKey []byte) bool
	Sign(privateKey, message []byte, context string) ([]byte, error)
	Verify(publicKey, message, signature []byte, context string) bool
}
