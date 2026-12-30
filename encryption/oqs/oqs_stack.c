#include "oqs_stack.h"

#define BOUNCE_OQS_STACK_SIZE (4u * 1024u * 1024u)
#define BOUNCE_OQS_MAX_WORKERS 8

typedef void (*oqs_work_fn)(void *);

#if defined(_WIN32)

#define WIN32_LEAN_AND_MEAN
#include <windows.h>

typedef struct oqs_job {
	oqs_work_fn fn;
	void *arg;
	int done;
	CONDITION_VARIABLE cv;
	struct oqs_job *next;
} oqs_job;

static INIT_ONCE pool_init_once = INIT_ONCE_STATIC_INIT;
static CRITICAL_SECTION pool_mu;
static CONDITION_VARIABLE pool_cv;
static oqs_job *pool_head = NULL;
static oqs_job *pool_tail = NULL;
static int pool_workers = 0;
static int pool_idle = 0;

static BOOL CALLBACK pool_init_fn(PINIT_ONCE once, PVOID param, PVOID *ctx) {
	(void)once;
	(void)param;
	(void)ctx;
	InitializeCriticalSection(&pool_mu);
	InitializeConditionVariable(&pool_cv);
	return TRUE;
}

static DWORD WINAPI pool_worker_main(LPVOID param) {
	(void)param;
	EnterCriticalSection(&pool_mu);
	for (;;) {
		while (pool_head == NULL) {
			pool_idle++;
			SleepConditionVariableCS(&pool_cv, &pool_mu, INFINITE);
			pool_idle--;
		}
		oqs_job *j = pool_head;
		pool_head = j->next;
		if (pool_head == NULL) {
			pool_tail = NULL;
		}
		LeaveCriticalSection(&pool_mu);

		j->fn(j->arg);

		EnterCriticalSection(&pool_mu);
		j->done = 1;
		WakeConditionVariable(&j->cv);
	}
	return 0;
}

static int run_on_large_stack(oqs_work_fn fn, void *arg) {
	InitOnceExecuteOnce(&pool_init_once, pool_init_fn, NULL, NULL);

	oqs_job job;
	job.fn = fn;
	job.arg = arg;
	job.done = 0;
	job.next = NULL;
	InitializeConditionVariable(&job.cv);

	EnterCriticalSection(&pool_mu);
	if (pool_idle == 0 && pool_workers < BOUNCE_OQS_MAX_WORKERS) {
		HANDLE h = CreateThread(NULL, BOUNCE_OQS_STACK_SIZE, pool_worker_main, NULL,
			STACK_SIZE_PARAM_IS_A_RESERVATION, NULL);
		if (h != NULL) {
			CloseHandle(h);
			pool_workers++;
		}
	}
	if (pool_workers == 0) {
		LeaveCriticalSection(&pool_mu);
		return -1;
	}
	if (pool_tail == NULL) {
		pool_head = &job;
		pool_tail = &job;
	} else {
		pool_tail->next = &job;
		pool_tail = &job;
	}
	WakeConditionVariable(&pool_cv);
	while (!job.done) {
		SleepConditionVariableCS(&job.cv, &pool_mu, INFINITE);
	}
	LeaveCriticalSection(&pool_mu);
	return 0;
}

#else

#include <pthread.h>

typedef struct oqs_job {
	oqs_work_fn fn;
	void *arg;
	int done;
	pthread_cond_t cv;
	struct oqs_job *next;
} oqs_job;

static pthread_mutex_t pool_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t pool_cv = PTHREAD_COND_INITIALIZER;
static oqs_job *pool_head = NULL;
static oqs_job *pool_tail = NULL;
static int pool_workers = 0;
static int pool_idle = 0;

static void *pool_worker_main(void *param) {
	(void)param;
	pthread_mutex_lock(&pool_mu);
	for (;;) {
		while (pool_head == NULL) {
			pool_idle++;
			pthread_cond_wait(&pool_cv, &pool_mu);
			pool_idle--;
		}
		oqs_job *j = pool_head;
		pool_head = j->next;
		if (pool_head == NULL) {
			pool_tail = NULL;
		}
		pthread_mutex_unlock(&pool_mu);

		j->fn(j->arg);

		pthread_mutex_lock(&pool_mu);
		j->done = 1;
		pthread_cond_signal(&j->cv);
	}
	return NULL;
}

static int spawn_worker(void) {
	pthread_attr_t attr;
	if (pthread_attr_init(&attr) != 0) {
		return -1;
	}
	if (pthread_attr_setstacksize(&attr, BOUNCE_OQS_STACK_SIZE) != 0) {
		pthread_attr_destroy(&attr);
		return -1;
	}
	pthread_attr_setdetachstate(&attr, PTHREAD_CREATE_DETACHED);
	pthread_t tid;
	int rc = pthread_create(&tid, &attr, pool_worker_main, NULL);
	pthread_attr_destroy(&attr);
	return rc == 0 ? 0 : -1;
}

static int run_on_large_stack(oqs_work_fn fn, void *arg) {
	oqs_job job;
	job.fn = fn;
	job.arg = arg;
	job.done = 0;
	job.next = NULL;
	if (pthread_cond_init(&job.cv, NULL) != 0) {
		return -1;
	}

	pthread_mutex_lock(&pool_mu);
	if (pool_idle == 0 && pool_workers < BOUNCE_OQS_MAX_WORKERS) {
		if (spawn_worker() == 0) {
			pool_workers++;
		}
	}
	if (pool_workers == 0) {
		pthread_mutex_unlock(&pool_mu);
		pthread_cond_destroy(&job.cv);
		return -1;
	}
	if (pool_tail == NULL) {
		pool_head = &job;
		pool_tail = &job;
	} else {
		pool_tail->next = &job;
		pool_tail = &job;
	}
	pthread_cond_signal(&pool_cv);
	while (!job.done) {
		pthread_cond_wait(&job.cv, &pool_mu);
	}
	pthread_mutex_unlock(&pool_mu);
	pthread_cond_destroy(&job.cv);
	return 0;
}

#endif

typedef struct {
	uint8_t *pk;
	uint8_t *sk;
	OQS_STATUS rc;
} hqc5_keypair_args;

static void do_hqc5_keypair(void *p) {
	hqc5_keypair_args *a = (hqc5_keypair_args *)p;
	a->rc = OQS_KEM_hqc_5_keypair(a->pk, a->sk);
}

OQS_STATUS bounce_oqs_hqc5_keypair(uint8_t *pk, uint8_t *sk) {
	hqc5_keypair_args a = { pk, sk, OQS_ERROR };
	if (run_on_large_stack(do_hqc5_keypair, &a) != 0) {
		return OQS_ERROR;
	}
	return a.rc;
}

typedef struct {
	uint8_t *ct;
	uint8_t *ss;
	const uint8_t *pk;
	OQS_STATUS rc;
} hqc5_encaps_args;

static void do_hqc5_encaps(void *p) {
	hqc5_encaps_args *a = (hqc5_encaps_args *)p;
	a->rc = OQS_KEM_hqc_5_encaps(a->ct, a->ss, a->pk);
}

OQS_STATUS bounce_oqs_hqc5_encaps(uint8_t *ct, uint8_t *ss, const uint8_t *pk) {
	hqc5_encaps_args a = { ct, ss, pk, OQS_ERROR };
	if (run_on_large_stack(do_hqc5_encaps, &a) != 0) {
		return OQS_ERROR;
	}
	return a.rc;
}

typedef struct {
	uint8_t *ss;
	const uint8_t *ct;
	const uint8_t *sk;
	OQS_STATUS rc;
} hqc5_decaps_args;

static void do_hqc5_decaps(void *p) {
	hqc5_decaps_args *a = (hqc5_decaps_args *)p;
	a->rc = OQS_KEM_hqc_5_decaps(a->ss, a->ct, a->sk);
}

OQS_STATUS bounce_oqs_hqc5_decaps(uint8_t *ss, const uint8_t *ct, const uint8_t *sk) {
	hqc5_decaps_args a = { ss, ct, sk, OQS_ERROR };
	if (run_on_large_stack(do_hqc5_decaps, &a) != 0) {
		return OQS_ERROR;
	}
	return a.rc;
}

typedef struct {
	uint8_t *pk;
	uint8_t *sk;
	OQS_STATUS rc;
} mayo5_keypair_args;

static void do_mayo5_keypair(void *p) {
	mayo5_keypair_args *a = (mayo5_keypair_args *)p;
	a->rc = OQS_SIG_mayo_5_keypair(a->pk, a->sk);
}

OQS_STATUS bounce_oqs_mayo5_keypair(uint8_t *pk, uint8_t *sk) {
	mayo5_keypair_args a = { pk, sk, OQS_ERROR };
	if (run_on_large_stack(do_mayo5_keypair, &a) != 0) {
		return OQS_ERROR;
	}
	return a.rc;
}

typedef struct {
	uint8_t *sig;
	size_t *sig_len;
	const uint8_t *msg;
	size_t msg_len;
	const uint8_t *sk;
	OQS_STATUS rc;
} mayo5_sign_args;

static void do_mayo5_sign(void *p) {
	mayo5_sign_args *a = (mayo5_sign_args *)p;
	a->rc = OQS_SIG_mayo_5_sign(a->sig, a->sig_len, a->msg, a->msg_len, a->sk);
}

OQS_STATUS bounce_oqs_mayo5_sign(uint8_t *sig, size_t *sig_len, const uint8_t *msg, size_t msg_len, const uint8_t *sk) {
	mayo5_sign_args a = { sig, sig_len, msg, msg_len, sk, OQS_ERROR };
	if (run_on_large_stack(do_mayo5_sign, &a) != 0) {
		return OQS_ERROR;
	}
	return a.rc;
}

typedef struct {
	const uint8_t *msg;
	size_t msg_len;
	const uint8_t *sig;
	size_t sig_len;
	const uint8_t *pk;
	OQS_STATUS rc;
} mayo5_verify_args;

static void do_mayo5_verify(void *p) {
	mayo5_verify_args *a = (mayo5_verify_args *)p;
	a->rc = OQS_SIG_mayo_5_verify(a->msg, a->msg_len, a->sig, a->sig_len, a->pk);
}

OQS_STATUS bounce_oqs_mayo5_verify(const uint8_t *msg, size_t msg_len, const uint8_t *sig, size_t sig_len, const uint8_t *pk) {
	mayo5_verify_args a = { msg, msg_len, sig, sig_len, pk, OQS_ERROR };
	if (run_on_large_stack(do_mayo5_verify, &a) != 0) {
		return OQS_ERROR;
	}
	return a.rc;
}
