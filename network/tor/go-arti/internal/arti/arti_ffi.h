/* C ABI exported by rust/arti-ffi.
 *
 * Conventions:
 *   - Handles are opaque and must be released with their matching *_free().
 *   - Structured values cross as JSON strings; free them with
 *     arti_string_free(). NULL means "nothing", not "error", unless the
 *     function also takes an err_out.
 *   - Fallible calls take err_out; on failure they return NULL or -1 and
 *     store an owned message there, which the caller frees with
 *     arti_string_free().
 *   - arti_version() returns a static string that must NOT be freed.
 */

#ifndef ARTI_FFI_H
#define ARTI_FFI_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct arti_client arti_client_t;
typedef struct arti_onion  arti_onion_t;
typedef struct arti_stream arti_stream_t;
typedef struct arti_cancel arti_cancel_t;

/* Return codes for stream I/O operations. */
#define ARTI_IO_OK       0
#define ARTI_IO_ERR     -1
#define ARTI_IO_TIMEOUT -2
#define ARTI_IO_CLOSED  -3

/* Version of Arti backing this library, e.g. "Arti 0.48". Statically
 * allocated; do not free. */
const char *arti_version(void);

/* Create a client from a JSON configuration blob. NULL on failure. */
arti_client_t *arti_client_new(const char *config_json, char **err_out);

/* Start background tasks. Returns 0 on success, -1 on failure.
 * Does not block or bind local sockets. */
int arti_client_start(arti_client_t *client, char **err_out);

/* Block until the client is shut down. Returns 0, or -1 on a NULL handle. */
int arti_client_wait(arti_client_t *client);

/* Ask the client to stop, unblocking arti_client_wait(), dials, accepts,
 * and open streams. */
void arti_client_shutdown(arti_client_t *client);

/* Release a client handle. Implies shutdown. */
void arti_client_free(arti_client_t *client);

/* Current bootstrap phase as JSON:
 *   {"progress":<0-100>,"tag":"...","summary":"...","liveness":"up"|"down"} */
char *arti_bootstrap_status(arti_client_t *client);

/* Enable (non-zero) or disable (zero) use of the Tor network.
 * Returns 0 on success, -1 on failure. */
int arti_set_network_enabled(arti_client_t *client, int enabled, char **err_out);

/* 1 if the network is enabled, 0 if not, -1 on a NULL handle. */
int arti_network_enabled(arti_client_t *client);

/* One-shot cancellation token for blocking calls like arti_client_connect(). */
arti_cancel_t *arti_cancel_new(void);
void arti_cancel_trigger(arti_cancel_t *cancel);
void arti_cancel_free(arti_cancel_t *cancel);

/* Open an outbound Tor stream directly to host:port.
 * cancel may be NULL. Returns NULL on failure with message in err_out. */
arti_stream_t *arti_client_connect(arti_client_t *client,
                                   const char *host,
                                   uint16_t port,
                                   arti_cancel_t *cancel,
                                   char **err_out);

/* Launch an onion service and return an in-process listener handle.
 * Request JSON:
 *   {"key_type":"NEW"|"ED25519-V3","key_blob":"BEST"|<base64>,
 *    "ports":[80],"discard_pk":false}
 * On success writes response JSON to *resp_out (free with arti_string_free()):
 *   {"service_id":"<base32>","secret_key":"<base64>"}
 * Returns NULL on failure with message in err_out. */
arti_onion_t *arti_onion_listen(arti_client_t *client,
                                const char *req_json,
                                char **resp_out,
                                char **err_out);

/* Block until an inbound connection arrives on onion, or onion closes.
 * Writes the virtual port to *port_out (if non-NULL). When closed, sets
 * *closed_out = 1 (if non-NULL) and returns NULL. */
arti_stream_t *arti_onion_accept(arti_onion_t *onion,
                                 uint16_t *port_out,
                                 int *closed_out,
                                 char **err_out);

/* Stop publishing onion and unblock any in-flight arti_onion_accept(). */
void arti_onion_close(arti_onion_t *onion);

/* Release an onion listener handle. Implies arti_onion_close(). */
void arti_onion_free(arti_onion_t *onion);

/* Read up to len bytes into buf. Writes bytes read to *out_n (0 means EOF).
 * Returns ARTI_IO_OK, ARTI_IO_TIMEOUT, ARTI_IO_CLOSED, or ARTI_IO_ERR. */
int arti_stream_read(arti_stream_t *stream,
                     unsigned char *buf,
                     size_t len,
                     size_t *out_n,
                     char **err_out);

/* Write len bytes from buf and flush. Writes bytes transferred to *out_n.
 * Returns ARTI_IO_OK, ARTI_IO_TIMEOUT, ARTI_IO_CLOSED, or ARTI_IO_ERR. */
int arti_stream_write(arti_stream_t *stream,
                      const unsigned char *buf,
                      size_t len,
                      size_t *out_n,
                      char **err_out);

/* Set read/write deadline relative to now, in nanoseconds:
 *   rel_ns < 0  clears the deadline
 *   rel_ns == 0 expires immediately
 *   rel_ns > 0  expires rel_ns nanoseconds from now */
void arti_stream_set_read_deadline(arti_stream_t *stream, int64_t rel_ns);
void arti_stream_set_write_deadline(arti_stream_t *stream, int64_t rel_ns);

/* Close stream and unblock any in-flight read or write. Idempotent. */
void arti_stream_close(arti_stream_t *stream);

/* Release a stream handle. Implies arti_stream_close(). */
void arti_stream_free(arti_stream_t *stream);

/* Wait up to timeout_ms for the next asynchronous event, returned as JSON:
 *   {"type":"status_client","progress":N,"tag":"...","summary":"..."}
 *   {"type":"hs_desc","action":"UPLOAD"|"UPLOADED"|"FAILED",
 *    "address":"...","reason":"..."}
 * Returns NULL if no event arrived in time. */
char *arti_next_event(arti_client_t *client, int timeout_ms);

/* Start collecting Arti's log records at the given EnvFilter directives.
 * Returns 0 if installed, -1 if a subscriber was already present.
 * Process-wide: tracing permits only one subscriber. */
int arti_log_enable(const char *directives);

/* Wait up to timeout_ms for the next log record, as JSON:
 *   {"level":"INFO","target":"tor_dirmgr","message":"..."}
 * Returns NULL if none arrived in time. */
char *arti_next_log(int timeout_ms);

/* Derive the 32-byte public key from a 64-byte expanded secret key.
 * Writes 32 bytes to out. Returns 0 on success, -1 on failure. */
int arti_public_key(const unsigned char *secret, size_t secret_len, unsigned char *out);

/* Sign a message with a 64-byte expanded ed25519 secret key.
 * Writes 64 bytes to out. Returns 0 on success, -1 on failure. */
int arti_sign(const unsigned char *secret, size_t secret_len,
              const unsigned char *message, size_t message_len,
              unsigned char *out);

/* Free a string returned by this library (but not arti_version()). */
void arti_string_free(char *s);

#ifdef __cplusplus
}
#endif

#endif /* ARTI_FFI_H */
