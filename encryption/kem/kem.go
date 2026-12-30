package kem

// Algorithm is a stateless key encapsulation mechanism (KEM).
type Algorithm interface {
	Name() string
	PublicKeySize() int
	PrivateKeySize() int
	CiphertextSize() int
	SharedKeySize() int
	GenerateKey() (publicKey, privateKey []byte, err error)
	ValidPublicKey(publicKey []byte) bool
	ValidPrivateKey(privateKey []byte) bool
	Encapsulate(publicKey []byte) (sharedKey, ciphertext []byte, err error)
	Decapsulate(privateKey, ciphertext []byte) (sharedKey []byte, err error)
}
