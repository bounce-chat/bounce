#ifndef BOUNCE_OQS_STACK_H
#define BOUNCE_OQS_STACK_H

#include <stddef.h>
#include <stdint.h>
#include <oqs/oqs.h>

// MAYO-5 keygen/sign/verify allocate ~0.9-1.35 MiB on the C stack (and HQC-5
// allocates ~260 KiB), which overflows default worker thread stacks on OpenBSD
// (512 KiB), Windows (1 MiB), Android (1 MiB), macOS secondary threads (512 KiB),
// and musl Linux (128 KiB). Every wrapper below dispatches onto a pooled native
// worker thread created with a 4 MiB stack.

OQS_STATUS bounce_oqs_hqc5_keypair(uint8_t *pk, uint8_t *sk);
OQS_STATUS bounce_oqs_hqc5_encaps(uint8_t *ct, uint8_t *ss, const uint8_t *pk);
OQS_STATUS bounce_oqs_hqc5_decaps(uint8_t *ss, const uint8_t *ct, const uint8_t *sk);

OQS_STATUS bounce_oqs_mayo5_keypair(uint8_t *pk, uint8_t *sk);
OQS_STATUS bounce_oqs_mayo5_sign(uint8_t *sig, size_t *sig_len, const uint8_t *msg, size_t msg_len, const uint8_t *sk);
OQS_STATUS bounce_oqs_mayo5_verify(const uint8_t *msg, size_t msg_len, const uint8_t *sig, size_t sig_len, const uint8_t *pk);

#endif
