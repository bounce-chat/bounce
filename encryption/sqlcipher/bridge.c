#include <stddef.h>

typedef struct sqlcipher_provider sqlcipher_provider;
struct sqlcipher_provider {
	int (*init)(void);
	void (*shutdown)(void);
	const char* (*get_provider_name)(void *ctx);
	int (*add_random)(void *ctx, const void *buffer, int length);
	int (*random)(void *ctx, void *buffer, int length);
	int (*hmac)(void *ctx, int algorithm,
		const unsigned char *hmac_key, int key_sz,
		const unsigned char *in, int in_sz,
		const unsigned char *in2, int in2_sz,
		unsigned char *out);
	int (*kdf)(void *ctx, int algorithm,
		const unsigned char *pass, int pass_sz,
		const unsigned char *salt, int salt_sz,
		int workfactor,
		int key_sz, unsigned char *key);
	int (*cipher)(void *ctx, int mode,
		const unsigned char *key, int key_sz,
		const unsigned char *iv,
		const unsigned char *in, int in_sz,
		unsigned char *out);
	const char* (*get_cipher)(void *ctx);
	int (*get_key_sz)(void *ctx);
	int (*get_iv_sz)(void *ctx);
	int (*get_block_sz)(void *ctx);
	int (*get_hmac_sz)(void *ctx, int algorithm);
	int (*ctx_init)(void **ctx);
	int (*ctx_free)(void **ctx);
	int (*fips_status)(void *ctx);
	const char* (*get_provider_version)(void *ctx);
	sqlcipher_provider *next;
};

extern int sqlite3_initialize(void);
extern void *sqlcipher_malloc(unsigned long long sz);
extern void sqlcipher_free(void *ptr, unsigned long long sz);
extern int sqlcipher_register_provider(sqlcipher_provider *p);

extern int bounceSQLCipherRandom(void *buffer, int length);
extern int bounceSQLCipherHMAC(int algorithm, const unsigned char *hmac_key, int key_sz,
	const unsigned char *in, int in_sz, const unsigned char *in2, int in2_sz, unsigned char *out);
extern int bounceSQLCipherKDF(int algorithm, const unsigned char *pass, int pass_sz,
	const unsigned char *salt, int salt_sz, int workfactor, int key_sz, unsigned char *key);
extern int bounceSQLCipherCipher(int mode, const unsigned char *key, int key_sz,
	const unsigned char *iv, const unsigned char *in, int in_sz, unsigned char *out);

static const char *bounce_get_provider_name(void *ctx) {
	(void)ctx;
	return "bounce-hybrid";
}

static const char *bounce_get_provider_version(void *ctx) {
	(void)ctx;
	return "2.0.0";
}

static const char *bounce_get_cipher(void *ctx) {
	(void)ctx;
	return "chacha20-aes-256-cbc";
}

static int bounce_get_key_sz(void *ctx) {
	(void)ctx;
	return 64;
}

static int bounce_get_iv_sz(void *ctx) {
	(void)ctx;
	return 16;
}

static int bounce_get_block_sz(void *ctx) {
	(void)ctx;
	return 16;
}

static int bounce_get_hmac_sz(void *ctx, int algorithm) {
	(void)ctx;
	(void)algorithm;
	return 64;
}

static int bounce_add_random(void *ctx, const void *buffer, int length) {
	(void)ctx;
	(void)buffer;
	(void)length;
	return 0;
}

static int bounce_random(void *ctx, void *buffer, int length) {
	(void)ctx;
	return bounceSQLCipherRandom(buffer, length);
}

static int bounce_hmac(void *ctx, int algorithm,
	const unsigned char *hmac_key, int key_sz,
	const unsigned char *in, int in_sz,
	const unsigned char *in2, int in2_sz,
	unsigned char *out) {
	(void)ctx;
	return bounceSQLCipherHMAC(algorithm, hmac_key, key_sz, in, in_sz, in2, in2_sz, out);
}

static int bounce_kdf(void *ctx, int algorithm,
	const unsigned char *pass, int pass_sz,
	const unsigned char *salt, int salt_sz,
	int workfactor,
	int key_sz, unsigned char *key) {
	(void)ctx;
	return bounceSQLCipherKDF(algorithm, pass, pass_sz, salt, salt_sz, workfactor, key_sz, key);
}

static int bounce_cipher(void *ctx, int mode,
	const unsigned char *key, int key_sz,
	const unsigned char *iv,
	const unsigned char *in, int in_sz,
	unsigned char *out) {
	(void)ctx;
	return bounceSQLCipherCipher(mode, key, key_sz, iv, in, in_sz, out);
}

static int bounce_ctx_init(void **ctx) {
	*ctx = NULL;
	return 0;
}

static int bounce_ctx_free(void **ctx) {
	*ctx = NULL;
	return 0;
}

static int bounce_fips_status(void *ctx) {
	(void)ctx;
	return 0;
}

static sqlcipher_provider bounce_provider = {
	NULL,
	NULL,
	bounce_get_provider_name,
	bounce_add_random,
	bounce_random,
	bounce_hmac,
	bounce_kdf,
	bounce_cipher,
	bounce_get_cipher,
	bounce_get_key_sz,
	bounce_get_iv_sz,
	bounce_get_block_sz,
	bounce_get_hmac_sz,
	bounce_ctx_init,
	bounce_ctx_free,
	bounce_fips_status,
	bounce_get_provider_version,
	NULL
};

int bounce_sqlcipher_register_hybrid_provider(void) {
	int rc = sqlite3_initialize();
	if (rc != 0) {
		return rc;
	}
	sqlcipher_provider *p = (sqlcipher_provider *)sqlcipher_malloc(sizeof(sqlcipher_provider));
	if (p == NULL) {
		return 7; /* SQLITE_NOMEM */
	}
	*p = bounce_provider;
	rc = sqlcipher_register_provider(p);
	if (rc != 0) {
		sqlcipher_free(p, sizeof(sqlcipher_provider));
	}
	return rc;
}
