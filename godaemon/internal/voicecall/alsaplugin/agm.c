#include <alsa/asoundlib.h>
#include <alsa/pcm_external.h>
#include <errno.h>
#include <pthread.h>
#include <stdint.h>
#include <sys/eventfd.h>
#include <sys/socket.h>
#include <sys/timerfd.h>
#include <sys/uio.h>
#include <sys/un.h>
#include <unistd.h>

enum { START = 1, STOP = 2, DATA = 3, HELLO = 0x414d4731 };
enum { RATE = 24000, MIN_PERIOD = 480, MAX_PERIOD = 1920, MIN_BUFFER = 1920, MAX_BUFFER = 9600, MAX_READS = 16, SILENCE_SECONDS = 3, MAX_STRAY = 65536 };
struct msg { uint32_t op, gen, a, b; };

struct agm {
	snd_pcm_ioplug_t io;
	int fd, ev, timer, play, on, armed, heard, over, dead;
	uint32_t gen;
	uint64_t moved, done, shown;
	snd_pcm_uframes_t avail_min;
	unsigned char in[2 * MAX_BUFFER];
	size_t have, stray;
	pthread_mutex_t mu;
};

static struct agm *lock(snd_pcm_ioplug_t *io) {
	struct agm *p = io->private_data;
	pthread_mutex_lock(&p->mu);
	return p;
}

static void unlock(struct agm **p) { pthread_mutex_unlock(&(*p)->mu); }

#define LOCKED __attribute__((cleanup(unlock))) struct agm *

static ssize_t get(struct agm *p, void *b, size_t n) {
	ssize_t r;
	do r = recv(p->fd, b, n, MSG_DONTWAIT);
	while (r < 0 && errno == EINTR);
	if (r == 0 || (r < 0 && errno != EAGAIN)) p->dead = 1;
	return r;
}

static void ignore(struct agm *p, size_t n) {
	if ((p->stray += n) > MAX_STRAY) p->dead = 1;
}

static int put(struct agm *p, struct msg m, void *b, size_t n) {
	struct iovec v[2] = {{&m, sizeof m}, {b, n}};
	struct msghdr h = {.msg_iov = v, .msg_iovlen = 2};
	ssize_t r;
	if (p->dead) return -ENODEV;
	do r = sendmsg(p->fd, &h, MSG_NOSIGNAL | MSG_DONTWAIT);
	while (r < 0 && errno == EINTR);
	if (r == (ssize_t)(sizeof m + n)) return 0;
	p->dead = 1;
	return -ENODEV;
}

static void credits(struct agm *p) {
	for (int i = 0; i < MAX_READS && !p->dead; i++) {
		ssize_t r = get(p, p->in + p->have, 8 * 64 - p->have);
		if (r <= 0) return;
		size_t at = 0;
		for (p->have += r; p->have - at >= 8; at += 8) {
			uint32_t v[2];
			memcpy(v, p->in + at, 8);
			if (v[0] > p->gen || !v[1] || (v[0] == p->gen && v[1] > p->moved - p->done)) {
				p->dead = 1;
				return;
			}
			if (v[0] < p->gen) {
				ignore(p, 8);
				continue;
			}
			p->done += v[1];
			p->heard = 1;
			p->stray = 0;
		}
		memmove(p->in, p->in + at, p->have -= at);
	}
}

static void skip(struct agm *p, size_t n) { memmove(p->in, p->in + n, p->have -= n); }

static void listen_in(struct agm *p) {
	for (int i = 0; i < MAX_READS && !p->dead; i++) {
		ssize_t r = get(p, p->in + p->have, sizeof p->in - p->have);
		if (r <= 0) return;
		p->have += r;
		p->heard = 1;
		if (p->on) p->stray = 0;
		else ignore(p, r);
		if (p->on && p->have >= p->io.buffer_size * 2) p->over = 1;
		if (!p->on || p->over) skip(p, p->have & ~(size_t)1);
	}
}

static uint64_t ready(struct agm *p) {
	if (!p->io.buffer_size) return 0;
	if (p->play) {
		credits(p);
		return p->io.buffer_size - (p->moved - p->done);
	}
	listen_in(p);
	return p->have / 2;
}

static void watch(struct agm *p) {
	uint64_t v;
	int due = p->on && (!p->play || p->moved > p->done), late = !p->heard && p->armed;
	p->heard = 0;
	if (due && late) {
		if (read(p->timer, &v, 8) == 8) p->dead = 1;
		return;
	}
	if (!due && !p->armed) return;
	struct itimerspec t = {.it_value.tv_sec = due ? SILENCE_SECONDS : 0};
	timerfd_settime(p->timer, 0, &t, NULL);
	p->armed = due;
}

static uint64_t update(struct agm *p) {
	uint64_t v = 1, r = ready(p);
	watch(p);
	if (p->dead || r >= p->avail_min) (void)!write(p->ev, &v, 8);
	else (void)!read(p->ev, &v, 8);
	return r;
}

static int check(struct agm *p) {
	if (!p->dead && !p->over) return 0;
	snd_pcm_ioplug_set_state(&p->io, p->dead ? SND_PCM_STATE_DISCONNECTED : SND_PCM_STATE_XRUN);
	return p->dead ? -ENODEV : -EPIPE;
}

static snd_pcm_sframes_t pointer(snd_pcm_ioplug_t *io) {
	LOCKED p = lock(io);
	uint64_t r = update(p);
	int err = check(p);
	if (err == -ENODEV) return io->buffer_size ? p->shown % io->buffer_size : 0;
	if (err < 0) return err;
	if (!p->play && io->state == SND_PCM_STATE_DRAINING) return -EPIPE;
	if (!io->buffer_size) return 0;
	uint64_t at = p->play ? p->done : p->moved + r;
	p->shown = at - p->shown < io->buffer_size ? at : p->shown + io->buffer_size - 1;
	return p->shown % io->buffer_size;
}

static snd_pcm_sframes_t transfer(snd_pcm_ioplug_t *io, const snd_pcm_channel_area_t *ar, snd_pcm_uframes_t off, snd_pcm_uframes_t size) {
	LOCKED p = lock(io);
	char *b = (char *)ar->addr + (ar->first + ar->step * off) / 8;
	int err = check(p);
	if (err < 0) return err;
	if (p->play) {
		if (size > io->buffer_size - (p->moved - p->done)) size = io->buffer_size - (p->moved - p->done);
		if (!size) return -EAGAIN;
		if (put(p, (struct msg){DATA, p->gen, size * 2, 0}, b, size * 2) < 0) return check(p);
	} else {
		if (size > p->have / 2) size = p->have / 2;
		if (!size) return -EAGAIN;
		memcpy(b, p->in, size * 2);
		skip(p, size * 2);
	}
	p->moved += size;
	update(p);
	return size;
}

static int prepare(snd_pcm_ioplug_t *io) {
	LOCKED p = lock(io);
	if (p->on) put(p, (struct msg){STOP, p->gen, 0, 0}, NULL, 0);
	p->gen++;
	p->moved = p->done = p->shown = 0;
	p->on = p->over = 0;
	p->stray = 0;
	if (!p->play) {
		listen_in(p);
		skip(p, p->have & ~(size_t)1);
	}
	update(p);
	return check(p);
}

static int start(snd_pcm_ioplug_t *io) {
	LOCKED p = lock(io);
	if (!p->play) listen_in(p);
	if (put(p, (struct msg){START, p->gen, io->period_size, io->buffer_size}, NULL, 0) < 0) return check(p);
	p->on = 1;
	update(p);
	return check(p);
}

static int stop(snd_pcm_ioplug_t *io) {
	LOCKED p = lock(io);
	put(p, (struct msg){STOP, p->gen, 0, 0}, NULL, 0);
	p->on = 0;
	watch(p);
	return 0;
}

static int swparams(snd_pcm_ioplug_t *io, snd_pcm_sw_params_t *s) {
	return snd_pcm_sw_params_get_avail_min(s, &((struct agm *)io->private_data)->avail_min);
}

static int pcount(snd_pcm_ioplug_t *io) {
	(void)io;
	return 3;
}

static int pdesc(snd_pcm_ioplug_t *io, struct pollfd *f, unsigned n) {
	struct agm *p = io->private_data;
	if (n < 3) return -EINVAL;
	f[0] = (struct pollfd){p->fd, POLLIN, 0};
	f[1] = (struct pollfd){p->ev, POLLIN, 0};
	f[2] = (struct pollfd){p->timer, POLLIN, 0};
	return 3;
}

static int prev(snd_pcm_ioplug_t *io, struct pollfd *f, unsigned n, unsigned short *re) {
	LOCKED p = lock(io);
	uint64_t r = update(p);
	(void)f;
	(void)n;
	*re = 0;
	if (check(p) < 0) *re = POLLERR | POLLHUP;
	else if (r >= p->avail_min) *re = p->play ? POLLOUT : POLLIN;
	return 0;
}

static int closep(snd_pcm_ioplug_t *io) {
	struct agm *p = io->private_data;
	close(p->fd);
	close(p->ev);
	close(p->timer);
	free(p);
	return 0;
}

static const snd_pcm_ioplug_callback_t cb = {
	.start = start, .stop = stop, .pointer = pointer, .transfer = transfer, .close = closep, .prepare = prepare,
	.sw_params = swparams, .poll_descriptors_count = pcount, .poll_descriptors = pdesc, .poll_revents = prev,
};

SND_PCM_PLUGIN_DEFINE_FUNC(agm) {
	snd_config_iterator_t i, next;
	const char *path = NULL;
	(void)root;
	snd_config_for_each(i, next, conf) {
		snd_config_t *n = snd_config_iterator_entry(i);
		const char *id;
		if (snd_config_get_id(n, &id) < 0) continue;
		if (!strcmp(id, "socket")) snd_config_get_string(n, &path);
	}
	struct sockaddr_un a = {.sun_family = AF_UNIX};
	if (!path || strlen(path) >= sizeof a.sun_path) return -EINVAL;
	strcpy(a.sun_path, path);
	struct agm *p = calloc(1, sizeof *p);
	if (!p) return -ENOMEM;
	p->play = stream == SND_PCM_STREAM_PLAYBACK;
	p->avail_min = 1;
	pthread_mutex_init(&p->mu, NULL);
	p->ev = eventfd(0, EFD_NONBLOCK | EFD_CLOEXEC);
	p->timer = timerfd_create(CLOCK_MONOTONIC, TFD_NONBLOCK | TFD_CLOEXEC);
	p->fd = socket(AF_UNIX, SOCK_STREAM | SOCK_CLOEXEC | SOCK_NONBLOCK, 0);
	int err = -ENODEV;
	if (p->ev < 0 || p->timer < 0 || p->fd < 0 || connect(p->fd, (void *)&a, sizeof a) < 0 || put(p, (struct msg){HELLO, p->play, 0, 0}, NULL, 0) < 0) goto bad;
	p->io.version = SND_PCM_IOPLUG_VERSION;
	p->io.name = "AG Man voice call";
	p->io.callback = &cb;
	p->io.private_data = p;
	p->io.mmap_rw = 0;
	if ((err = snd_pcm_ioplug_create(&p->io, name, stream, mode)) < 0) goto bad;
	static const unsigned acc[] = {SND_PCM_ACCESS_RW_INTERLEAVED, SND_PCM_ACCESS_MMAP_INTERLEAVED}, fmt[] = {SND_PCM_FORMAT_S16_LE};
	if ((err = snd_pcm_ioplug_set_param_list(&p->io, SND_PCM_IOPLUG_HW_ACCESS, 2, acc)) < 0 ||
	    (err = snd_pcm_ioplug_set_param_list(&p->io, SND_PCM_IOPLUG_HW_FORMAT, 1, fmt)) < 0 ||
	    (err = snd_pcm_ioplug_set_param_minmax(&p->io, SND_PCM_IOPLUG_HW_CHANNELS, 1, 1)) < 0 ||
	    (err = snd_pcm_ioplug_set_param_minmax(&p->io, SND_PCM_IOPLUG_HW_RATE, RATE, RATE)) < 0 ||
	    (err = snd_pcm_ioplug_set_param_minmax(&p->io, SND_PCM_IOPLUG_HW_PERIOD_BYTES, MIN_PERIOD, MAX_PERIOD)) < 0 ||
	    (err = snd_pcm_ioplug_set_param_minmax(&p->io, SND_PCM_IOPLUG_HW_BUFFER_BYTES, MIN_BUFFER, MAX_BUFFER)) < 0 ||
	    (err = snd_pcm_ioplug_set_param_minmax(&p->io, SND_PCM_IOPLUG_HW_PERIODS, 2, 20)) < 0) {
		snd_pcm_ioplug_delete(&p->io);
		return err;
	}
	*pcmp = p->io.pcm;
	return 0;
bad:
	if (p->fd >= 0) close(p->fd);
	if (p->ev >= 0) close(p->ev);
	if (p->timer >= 0) close(p->timer);
	free(p);
	return err;
}
SND_PCM_PLUGIN_SYMBOL(agm);
