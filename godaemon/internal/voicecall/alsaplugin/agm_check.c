#include <alsa/asoundlib.h>
#include <dirent.h>
#include <pthread.h>
#include <stdarg.h>
#include <stdatomic.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

enum { SLAM, MUTE, BACKLOG, FUZZ, DIE, CRUMB, CRUMB_DIE, LUMPS, MODES };
static const char *names[] = {"closes at once", "never answers", "never accepts", "sends garbage", "dies midway", "sends 3 bytes and stalls", "sends 3 bytes and dies", "plays and records in lumps"};
static const char *path;
static atomic_int mode, quit, failed;
static double worst;
static const char *worst_op = "";

static void fail(const char *fmt, ...) {
	va_list a;
	va_start(a, fmt);
	vprintf(fmt, a);
	va_end(a);
	failed = 1;
}

static double now(clockid_t c) {
	struct timespec t;
	clock_gettime(c, &t);
	return t.tv_sec + t.tv_nsec / 1e9;
}

static int fds(void) {
	int n = 0;
	DIR *d = opendir("/proc/self/fd");
	while (readdir(d)) n++;
	closedir(d);
	return n;
}

static void quiet(const char *f, int l, const char *fn, int e, const char *fmt, ...) {
	(void)f; (void)l; (void)fn; (void)e; (void)fmt;
}

static void nap(int ms) { usleep(ms * 1000); }

static void lumps(int fd) {
	uint32_t m[4], gen = 0, owed = 0;
	unsigned char b[9600] = {0};
	int mic = 0, on = 0;
	struct pollfd f = {fd, POLLIN, 0};
	for (double lump = now(CLOCK_MONOTONIC) + 0.1; !quit;) {
		if (poll(&f, 1, 2) > 0) {
			if (recv(fd, m, sizeof m, MSG_WAITALL) != sizeof m) return;
			if (m[0] == 3 && recv(fd, b, m[2], MSG_WAITALL) != (ssize_t)m[2]) return;
			if (m[0] == 0x414d4731) mic = !m[1];
			else if (m[1] != gen) gen = m[1], owed = 0;
			if (m[0] == 1) on = 1;
			if (m[0] == 2) on = 0;
			if (m[0] == 3) owed += m[2] / 2;
		}
		if (now(CLOCK_MONOTONIC) < lump) continue;
		lump += mic ? 0.02 : 0.1;
		memset(b, 0, sizeof b);
		if (mic && on) (void)!send(fd, b, 960, MSG_DONTWAIT | MSG_NOSIGNAL);
		uint32_t c[2] = {gen, owed};
		if (!mic && owed) (void)!send(fd, c, 8, MSG_NOSIGNAL);
		owed = 0;
	}
}

static void *talk(void *arg) {
	int fd = (int)(long)arg, m = mode;
	unsigned seed = fd * 7 + 1;
	unsigned char junk[6000];
	double end = now(CLOCK_MONOTONIC) + (m == DIE ? (rand_r(&seed) % 60) / 1e3 : 60);
	if (m == LUMPS) lumps(fd);
	if (m == CRUMB || m == CRUMB_DIE) (void)!send(fd, "abc", 3, MSG_NOSIGNAL);
	if (m == CRUMB_DIE) nap(30);
	while (m != SLAM && m != LUMPS && m != CRUMB_DIE && !quit && now(CLOCK_MONOTONIC) < end) {
		if (m == FUZZ || m == DIE) {
			ssize_t r = recv(fd, junk, sizeof junk, MSG_DONTWAIT);
			if (r == 0) break;
			size_t n = 1 + rand_r(&seed) % (rand_r(&seed) % 4 ? 12 : sizeof junk);
			for (size_t i = 0; i < n; i++) junk[i] = rand_r(&seed) % 3 ? 0 : rand_r(&seed);
			if (send(fd, junk, n, MSG_DONTWAIT | MSG_NOSIGNAL) < 0 && errno == EPIPE) break;
			usleep(rand_r(&seed) % 3000);
		} else {
			struct pollfd f = {fd, 0, 0};
			poll(&f, 1, 5);
			if (f.revents & POLLHUP) break;
		}
	}
	close(fd);
	return NULL;
}

static void *serve(void *arg) {
	int l = (int)(long)arg;
	while (!quit) {
		struct pollfd f = {l, POLLIN, 0};
		if (mode == BACKLOG || poll(&f, 1, 5) < 1) {
			if (mode == BACKLOG) nap(5);
			continue;
		}
		int fd = accept(l, NULL, NULL);
		pthread_t t;
		if (fd >= 0 && !pthread_create(&t, NULL, talk, (void *)(long)fd)) pthread_detach(t);
	}
	return NULL;
}

#define OP(name, limit, call) ({ \
	double t0 = now(CLOCK_MONOTONIC); \
	long got = (call); \
	double took = now(CLOCK_MONOTONIC) - t0; \
	if (took > worst) worst = took, worst_op = name; \
	if (took > (limit)) fail("  FAIL %s took %.2f s\n", name, took); \
	got; \
})

static snd_pcm_t *begin(int play, int flags, const char *name) {
	snd_pcm_t *h = NULL;
	if (OP("open", 0.5, snd_pcm_open(&h, name, play ? SND_PCM_STREAM_PLAYBACK : SND_PCM_STREAM_CAPTURE, flags)) < 0) return NULL;
	snd_pcm_hw_params_t *hw;
	snd_pcm_sw_params_t *sw;
	snd_pcm_uframes_t period = 480, buffer = 1920;
	snd_pcm_hw_params_alloca(&hw);
	snd_pcm_sw_params_alloca(&sw);
	snd_pcm_hw_params_any(h, hw);
	snd_pcm_hw_params_set_access(h, hw, SND_PCM_ACCESS_RW_INTERLEAVED);
	snd_pcm_hw_params_set_format(h, hw, SND_PCM_FORMAT_S16_LE);
	snd_pcm_hw_params_set_channels(h, hw, 1);
	snd_pcm_hw_params_set_rate(h, hw, strcmp(name, "default") ? 24000 : 48000, 0);
	snd_pcm_hw_params_set_period_size_near(h, hw, &period, NULL);
	snd_pcm_hw_params_set_buffer_size_near(h, hw, &buffer);
	if (snd_pcm_hw_params(h, hw) >= 0 && snd_pcm_sw_params_current(h, sw) >= 0) {
		snd_pcm_sw_params_set_avail_min(h, sw, period);
		snd_pcm_sw_params(h, sw);
	}
	return h;
}

static void churn(int play, unsigned seed) {
	snd_pcm_t *h = begin(play, seed & 1 ? SND_PCM_NONBLOCK : 0, seed & 2 ? "default" : "agmcall");
	if (!h) return;
	short b[2400] = {0};
	for (int i = 0; i < 25; i++) {
		snd_pcm_sframes_t delay;
		int n = 1 + rand_r(&seed) % 2400;
		switch (rand_r(&seed) % 10) {
		case 0: OP("wait", 0.8, snd_pcm_wait(h, 20)); break;
		case 1: OP("drop", 0.5, snd_pcm_drop(h)); break;
		case 2: OP("prepare", 0.5, snd_pcm_prepare(h)); break;
		case 3: OP("recover", 0.5, snd_pcm_recover(h, -EPIPE, 1)); break;
		case 4: OP("start", 0.5, snd_pcm_start(h)); break;
		case 5: OP("avail", 0.5, snd_pcm_avail(h)); break;
		case 6: OP("delay", 0.5, snd_pcm_delay(h, &delay)); break;
		case 7:
			if (rand_r(&seed) % 4 == 0) OP("drain", 3.6, snd_pcm_drain(h));
			break;
		default:
			if (play) OP("write", 3.6, snd_pcm_writei(h, b, n));
			else OP("read", 3.6, snd_pcm_readi(h, b, n));
		}
	}
	OP("close", 1.5, snd_pcm_close(h));
}

static void crumb(int dies) {
	snd_pcm_t *h = begin(0, SND_PCM_NONBLOCK, "agmcall");
	if (!h) return;
	OP("start", 0.5, snd_pcm_start(h));
	double cpu = now(CLOCK_THREAD_CPUTIME_ID);
	int r = OP("wait", 0.6, snd_pcm_wait(h, 300));
	cpu = now(CLOCK_THREAD_CPUTIME_ID) - cpu;
	if (cpu > 0.1) fail("  FAIL waiting burned %.2f s of CPU\n", cpu);
	if (dies ? r >= 0 : r != 0) fail("  FAIL wait returned %d\n", r);
	if (dies && snd_pcm_state(h) != SND_PCM_STATE_DISCONNECTED) fail("  FAIL a lost daemon left the state %s\n", snd_pcm_state_name(snd_pcm_state(h)));
	if (dies && snd_pcm_recover(h, r, 1) >= 0) fail("  FAIL a lost device was recovered\n");
	if (!dies && OP("endless wait", 3.6, snd_pcm_wait(h, -1)) >= 0) fail("  FAIL an endless wait did not fail\n");
	OP("close", 0.5, snd_pcm_close(h));
}

static atomic_int polling;

static void *poller(void *h) {
	while (polling) {
		struct pollfd f[8];
		unsigned short re;
		int n = snd_pcm_poll_descriptors(h, f, 8);
		if (n > 0 && poll(f, n, 1) >= 0) snd_pcm_poll_descriptors_revents(h, f, n, &re);
	}
	return NULL;
}

static void late(void) {
	short b[1920] = {0};
	snd_pcm_t *h = begin(1, 0, "agmcall");
	if (!h) return fail("  FAIL cannot play\n");
	pthread_t t;
	polling = 1;
	pthread_create(&t, NULL, poller, h);
	for (int i = 0; i < 4; i++) {
		snd_pcm_sframes_t n = OP("write", 0.4, snd_pcm_writei(h, b, 1920));
		if (n != 1920) fail("  FAIL wrote %ld\n", n);
		if (i == 1) OP("start", 0.1, snd_pcm_start(h));
		nap(250);
		n = snd_pcm_avail(h);
		if (n < 1919) fail("  FAIL %ld free after everything was played\n", n);
	}
	OP("write", 0.4, snd_pcm_writei(h, b, 1920));
	int err = OP("drain", 0.6, snd_pcm_drain(h));
	polling = 0;
	pthread_join(t, NULL);
	if (err) fail("  FAIL drain: %s\n", snd_strerror(err));
	OP("close", 0.1, snd_pcm_close(h));
	if (!(h = begin(0, 0, "agmcall"))) return fail("  FAIL cannot record\n");
	for (int i = 0; i < 3; i++) {
		snd_pcm_sframes_t n = OP("read", 0.4, snd_pcm_readi(h, b, 960));
		if (n != 960) fail("  FAIL read %ld\n", n);
		nap(250);
		n = snd_pcm_readi(h, b, 960);
		if (n != -EPIPE) fail("  FAIL a late reader got %ld\n", n);
		if ((err = snd_pcm_recover(h, n, 1))) fail("  FAIL recover: %s\n", snd_strerror(err));
	}
	OP("read", 0.4, snd_pcm_readi(h, b, 960));
	nap(250);
	if (snd_pcm_readi(h, b, 960) != -EPIPE || (err = snd_pcm_prepare(h))) fail("  FAIL no overrun\n");
	for (double end = now(CLOCK_MONOTONIC) + 2.5; now(CLOCK_MONOTONIC) < end;) {
		snd_pcm_avail(h);
		OP("wait", 0.2, snd_pcm_wait(h, 50));
	}
	if ((err = OP("read", 0.4, snd_pcm_readi(h, b, 960))) != 960) fail("  FAIL idle after an overrun, then read: %d\n", err);
	OP("drain", 0.1, snd_pcm_drain(h));
	OP("close", 0.1, snd_pcm_close(h));
}

static void *worker(void *arg) {
	for (int i = 0; i < 6; i++) churn(i & 1, (unsigned)(long)arg * 100 + i);
	return NULL;
}

int main(int argc, char **argv) {
	if (argc != 3) return 2;
	path = argv[1];
	int only = atoi(argv[2]);
	setvbuf(stdout, NULL, _IONBF, 0);
	snd_pcm_t *h;
	snd_lib_error_set_handler(quiet);
	int err = snd_pcm_open(&h, "agmcall", SND_PCM_STREAM_CAPTURE, 0), before = fds();
	for (int i = 0; i < 300; i++) err = OP("open", 0.2, snd_pcm_open(&h, "agmcall", i & 1, 0));
	if (err != -ENODEV || fds() != before) fail("  FAIL no call: %s, %d fds before, %d after\n", snd_strerror(err), before, fds());
	printf("no call open: %s, worst %.0f ms\n", snd_strerror(err), worst * 1e3);
	for (int m = 0; m < MODES; m++) {
		if (m != only) continue;
		struct sockaddr_un a = {.sun_family = AF_UNIX};
		strncpy(a.sun_path, path, sizeof a.sun_path - 1);
		unlink(path);
		int l = socket(AF_UNIX, SOCK_STREAM | SOCK_CLOEXEC, 0);
		if (l < 0 || bind(l, (void *)&a, sizeof a) || listen(l, m == BACKLOG ? 0 : 16)) return 3;
		mode = m;
		quit = 0;
		worst = 0;
		pthread_t s, w[8];
		pthread_create(&s, NULL, serve, (void *)(long)l);
		if (m == CRUMB || m == CRUMB_DIE) {
			for (int i = 0; i < 4; i++) crumb(m == CRUMB_DIE);
		} else if (m == LUMPS) {
			late();
		} else {
			for (long i = 0; i < 8; i++) pthread_create(&w[i], NULL, worker, (void *)(i + m * 10));
			for (int i = 0; i < 8; i++) pthread_join(w[i], NULL);
		}
		quit = 1;
		pthread_join(s, NULL);
		close(l);
		for (int i = 0; i < 100 && fds() != before; i++) nap(20);
		if (fds() != before) fail("  FAIL %d fds before, %d after\n", before, fds());
		printf("the daemon %s: slowest call %s, %.0f ms\n", names[m], worst_op, worst * 1e3);
	}
	unlink(path);
	snd_config_update_free_global();
	puts(failed ? "FAILED" : "PASSED");
	return failed;
}
