#ifndef BOUNCE_I2PD_FFI_H
#define BOUNCE_I2PD_FFI_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

// Result codes returned by i2pd_* functions.
#define I2PD_OK          0
#define I2PD_ERR_FAILED  -1
#define I2PD_ERR_TIMEOUT -2
#define I2PD_ERR_CLOSED  -3
#define I2PD_ERR_EOF     -4
#define I2PD_ERR_INVALID -5

typedef struct i2pd_stream i2pd_stream_t;

typedef struct {
	const char* data_dir;
	const char* certs_dir;
	const uint8_t* private_keys;
	size_t private_keys_len;
	uint16_t local_port;
	int inbound_length;
	int outbound_length;
	int inbound_quantity;
	int outbound_quantity;
	int enable_ipv4;
	int enable_ipv6;
	int enable_relay;
	int relay_bandwidth_kbps;
	int relay_share_ratio;
	uint32_t max_transit_tunnels;
	const char* log_level; // "debug", "info", "warn", "error", "none"
} i2pd_config_t;

typedef struct {
	int router_running;
	int destination_ready;
	int network_status;
	uint32_t known_routers;
	uint32_t active_peers;
	uint32_t inbound_tunnels;
	uint32_t outbound_tunnels;
	int tunnel_creation_success_rate; // 0..100 percent
	uint64_t total_received_bytes;
	uint64_t total_sent_bytes;
	uint32_t in_bandwidth_bps;
	uint32_t out_bandwidth_bps;
} i2pd_status_t;

// Router lifecycle (single client-only router per OS process, zero local listeners).
int  i2pd_start(const i2pd_config_t* cfg, char** err_out);
void i2pd_stop(void);
void i2pd_set_online(int online);
void i2pd_get_status(i2pd_status_t* out);

// Stream accept / dial.
int i2pd_accept(int timeout_ms, i2pd_stream_t** out_stream, char** err_out);
int i2pd_dial(const char* b32_addr, uint16_t remote_port, int timeout_ms, i2pd_stream_t** out_stream, char** err_out);

// Stream I/O. timeout_ms < 0 waits indefinitely; 0 checks without blocking.
int  i2pd_stream_read(i2pd_stream_t* s, uint8_t* buf, size_t cap, int timeout_ms, size_t* n_out, char** err_out);
int  i2pd_stream_write(i2pd_stream_t* s, const uint8_t* buf, size_t len, int timeout_ms, size_t* n_out, char** err_out);
void i2pd_stream_close(i2pd_stream_t* s);
void i2pd_stream_free(i2pd_stream_t* s);
int  i2pd_stream_remote_b32(i2pd_stream_t* s, char* out_buf, size_t out_cap);

// Log ring buffer drained by Go (returns line length >0, 0 on timeout, -1 when stopped).
int i2pd_pop_log(char* out_buf, size_t out_cap, int timeout_ms);

// Utility: validates a PrivateKeys blob with libi2pd and writes its 52-char .b32 hash.
int i2pd_validate_private_keys(const uint8_t* buf, size_t len, char* b32_out, size_t b32_cap, char** err_out);

// Returns the compiled i2pd version string (static storage, do not free).
const char* i2pd_version(void);

// Frees error strings allocated by err_out.
void i2pd_free_string(char* s);

#ifdef __cplusplus
}
#endif

#endif // BOUNCE_I2PD_FFI_H
