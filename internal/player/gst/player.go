//go:build linux

// Package gst provides a GStreamer-backed audio player for URI-based streams.
// It wraps a playbin (or playbin3 fallback) pipeline via CGO, handling HLS
// manifests, plain HTTPS audio files, and eventual authenticated streams.
package gst

/*
#cgo pkg-config: gstreamer-1.0
#cgo LDFLAGS: -lm
#include <gst/gst.h>
#include <arpa/inet.h>
#include <errno.h>
#include <limits.h>
#include <math.h>
#include <netinet/in.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <unistd.h>

#define VIBEZ_EQ_BANDS 10

static const double vibez_eq_freqs[VIBEZ_EQ_BANDS] = {
    29.0, 59.0, 119.0, 237.0, 474.0, 947.0, 1889.0, 3770.0, 7523.0, 15011.0
};

typedef struct {
    double b0, b1, b2, a1, a2;
    double z1[2], z2[2];
    gboolean active;
} VibezBiquad;

static void vibez_biquad_design(VibezBiquad* bq, double fs, double f0, double gain_db) {
    if (!isfinite(fs) || !isfinite(f0) || !isfinite(gain_db) ||
        fabs(gain_db) < 0.01 || fs <= 0.0 || f0 <= 0.0 || f0 >= fs * 0.45) {
        bq->active = FALSE;
        bq->z1[0] = bq->z1[1] = 0.0;
        bq->z2[0] = bq->z2[1] = 0.0;
        return;
    }
    double A = pow(10.0, gain_db / 40.0);
    double w0 = 2.0 * 3.14159265358979323846 * f0 / fs;
    double alpha = sin(w0) / (2.0 * 1.4);
    double cw = cos(w0);
    double a0 = 1.0 + alpha / A;
    bq->b0 = (1.0 + alpha * A) / a0;
    bq->b1 = (-2.0 * cw) / a0;
    bq->b2 = (1.0 - alpha * A) / a0;
    bq->a1 = (-2.0 * cw) / a0;
    bq->a2 = (1.0 - alpha / A) / a0;
    bq->active = TRUE;
}

static inline double vibez_biquad_run(VibezBiquad* bq, double x, int ch) {
    if (!isfinite(x)) x = 0.0;
    double y = bq->b0 * x + bq->z1[ch];
    double z1 = bq->b1 * x - bq->a1 * y + bq->z2[ch];
    double z2 = bq->b2 * x - bq->a2 * y;
    if (!isfinite(y) || !isfinite(z1) || !isfinite(z2)) {
        bq->z1[ch] = 0.0;
        bq->z2[ch] = 0.0;
        return 0.0;
    }
    bq->z1[ch] = z1;
    bq->z2[ch] = z2;
    return y;
}

typedef struct {
    GMutex mu;
    gchar* next_uri;
    gboolean trim_next; // the next stream to start is a whole track
    gboolean trim_cur;  // the current stream's first segment still needs trimming
    guint64 trimmed;    // time cut from earlier streams since the last flush
    gdouble eq_gains[VIBEZ_EQ_BANDS];
    guint32 eq_ver;
    guint32 eq_seen;
    gint eq_rate;
    gint eq_active;     // atomic bool: 0 = flat EQ lock-free bypass, 1 = active
    gint cap_rate;      // cached audio caps from GST_EVENT_CAPS
    gint cap_channels;
    gboolean cap_s16;
    gboolean cap_f32;
    int active_bands[VIBEZ_EQ_BANDS];
    int n_active_bands;
    VibezBiquad eq_bank[VIBEZ_EQ_BANDS];
} VibezGstState;

static void vibez_parse_audio_caps(GstCaps* caps, gint* rate, gint* channels, gboolean* is_s16, gboolean* is_f32) {
    *rate = 0;
    *channels = 0;
    *is_s16 = FALSE;
    *is_f32 = FALSE;
    if (!caps || gst_caps_get_size(caps) == 0) return;
    GstStructure* s = gst_caps_get_structure(caps, 0);
    if (!s) return;
    gst_structure_get_int(s, "rate", rate);
    gst_structure_get_int(s, "channels", channels);
    const gchar* fmt = gst_structure_get_string(s, "format");
    if (fmt) {
        if (strcmp(fmt, "S16LE") == 0) *is_s16 = TRUE;
        else if (strcmp(fmt, "F32LE") == 0) *is_f32 = TRUE;
    }
}

// ── Embedded GstElement: vibez_aac_parse ────────────────────────────────────
// Parses ADTS AAC frames into raw AAC frames with codec_data (AudioSpecificConfig)
// and TIME segments so decodebin3/playbin3 works without gst-plugins-good's aacparse.

typedef struct {
    GstElement parent;
    GstPad* sinkpad;
    GstPad* srcpad;
    GByteArray* adapter;
    GstEvent* pending_segment;
    gint rate;
    gint channels;
    gboolean caps_set;
    gboolean synced;
    guint8 hdr_proto[4];
    guint64 frames_pushed;
} VibezAacParse;

typedef struct {
    GstElementClass parent_class;
} VibezAacParseClass;

static GType vibez_aac_parse_get_type(void);
G_DEFINE_TYPE(VibezAacParse, vibez_aac_parse, GST_TYPE_ELEMENT)

// ADTS only. qtdemux hands decodebin3 raw framed AAC for local .m4a files;
// ranked above aacparse, this parser would otherwise be plugged after it,
// find no syncwords, and drop every buffer.
static GstStaticPadTemplate vibez_aac_sink_tmpl = GST_STATIC_PAD_TEMPLATE(
    "sink",
    GST_PAD_SINK,
    GST_PAD_ALWAYS,
    GST_STATIC_CAPS("audio/mpeg, mpegversion=(int){ 2, 4 }, stream-format=(string)adts")
);

static GstStaticPadTemplate vibez_aac_src_tmpl = GST_STATIC_PAD_TEMPLATE(
    "src",
    GST_PAD_SRC,
    GST_PAD_ALWAYS,
    GST_STATIC_CAPS("audio/mpeg, framed=(boolean)true, mpegversion=(int){ 2, 4 }, stream-format=(string){ raw, adts }")
);

static const int vibez_adts_rates[16] = {
    96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050,
    16000, 12000, 11025, 8000, 7350, 0, 0, 0
};

#define VIBEZ_AAC_MAX_ADAPTER (1u << 20)

static GstFlowReturn vibez_aac_parse_chain(GstPad* pad, GstObject* parent, GstBuffer* buf) {
    VibezAacParse* self = (VibezAacParse*)parent;
    GstMapInfo map;
    if (gst_buffer_map(buf, &map, GST_MAP_READ)) {
        if (map.size > VIBEZ_AAC_MAX_ADAPTER || self->adapter->len > VIBEZ_AAC_MAX_ADAPTER - map.size) {
            gst_buffer_unmap(buf, &map);
            gst_buffer_unref(buf);
            g_byte_array_set_size(self->adapter, 0);
            self->synced = FALSE;
            return GST_FLOW_ERROR;
        }
        g_byte_array_append(self->adapter, map.data, map.size);
        gst_buffer_unmap(buf, &map);
    }
    gst_buffer_unref(buf);

    GstFlowReturn ret = GST_FLOW_OK;
    guint offset = 0;
    guint len = self->adapter->len;
    const guint8* data = self->adapter->data;

    while (offset + 7 <= len) {
        if (data[offset] != 0xFF || (data[offset + 1] & 0xF6) != 0xF0) {
            self->synced = FALSE;
            offset++;
            continue;
        }
        guint hdr_len = (data[offset + 1] & 0x01) ? 7 : 9;
        guint frame_len = ((guint)(data[offset + 3] & 0x03) << 11) |
                          ((guint)data[offset + 4] << 3) |
                          ((guint)(data[offset + 5] >> 5) & 0x07);
        int freq_idx = (data[offset + 2] >> 2) & 0x0F;
        int chan_cfg = ((data[offset + 2] & 0x01) << 2) | ((data[offset + 3] >> 6) & 0x03);
        int rate = vibez_adts_rates[freq_idx];
        if (frame_len <= hdr_len || rate <= 0 || chan_cfg == 0) {
            self->synced = FALSE;
            offset++;
            continue;
        }
        if (self->synced &&
            (data[offset + 1] != self->hdr_proto[1] ||
             data[offset + 2] != self->hdr_proto[2] ||
             (data[offset + 3] & 0xFC) != (self->hdr_proto[3] & 0xFC))) {
            self->synced = FALSE;
            offset++;
            continue;
        }
        if (offset + frame_len > len) {
            break;
        }
        // When unsynced, verify that the byte immediately after this candidate
        // frame is another valid ADTS header with matching stream parameters.
        if (!self->synced) {
            if (offset + frame_len + 7 <= len) {
                const guint8* next = data + offset + frame_len;
                if (next[0] != 0xFF ||
                    next[1] != data[offset + 1] ||
                    next[2] != data[offset + 2] ||
                    (next[3] & 0xFC) != (data[offset + 3] & 0xFC)) {
                    offset++;
                    continue;
                }
            } else if (offset > 0) {
                // Wait for more bytes to confirm mid-buffer resync candidate.
                break;
            }
            self->synced = TRUE;
            memcpy(self->hdr_proto, data + offset, 4);
        }

        int profile = ((data[offset + 2] >> 6) & 0x03) + 1;
        int channels = (chan_cfg == 7) ? 8 : chan_cfg;
        if (!self->caps_set || self->rate != rate || self->channels != channels) {
            self->rate = rate;
            self->channels = channels;
            self->caps_set = TRUE;

            guint8 asc[2];
            asc[0] = (guint8)((profile << 3) | ((freq_idx >> 1) & 0x07));
            asc[1] = (guint8)(((freq_idx & 0x01) << 7) | (chan_cfg << 3));
            GstBuffer* codec_buf = gst_buffer_new_allocate(NULL, 2, NULL);
            if (!codec_buf) {
                ret = GST_FLOW_ERROR;
                break;
            }
            gst_buffer_fill(codec_buf, 0, asc, 2);

            GstCaps* caps = gst_caps_new_simple("audio/mpeg",
                "mpegversion", G_TYPE_INT, 4,
                "framed", G_TYPE_BOOLEAN, TRUE,
                "stream-format", G_TYPE_STRING, "raw",
                "rate", G_TYPE_INT, rate,
                "channels", G_TYPE_INT, channels,
                "codec_data", GST_TYPE_BUFFER, codec_buf,
                NULL);
            gst_buffer_unref(codec_buf);
            gst_pad_set_caps(self->srcpad, caps);
            gst_caps_unref(caps);

            if (self->pending_segment) {
                gst_pad_push_event(self->srcpad, self->pending_segment);
                self->pending_segment = NULL;
            } else {
                GstSegment seg;
                gst_segment_init(&seg, GST_FORMAT_TIME);
                gst_pad_push_event(self->srcpad, gst_event_new_segment(&seg));
            }
        }

        guint raw_len = frame_len - hdr_len;
        GstBuffer* out = gst_buffer_new_allocate(NULL, raw_len, NULL);
        if (!out) {
            ret = GST_FLOW_ERROR;
            break;
        }
        gst_buffer_fill(out, 0, data + offset + hdr_len, raw_len);
        GstClockTime pts = gst_util_uint64_scale_int(self->frames_pushed * 1024, GST_SECOND, rate);
        GstClockTime dur = gst_util_uint64_scale_int(1024, GST_SECOND, rate);
        GST_BUFFER_PTS(out) = pts;
        GST_BUFFER_DTS(out) = pts;
        GST_BUFFER_DURATION(out) = dur;
        self->frames_pushed++;

        offset += frame_len;
        ret = gst_pad_push(self->srcpad, out);
        if (ret != GST_FLOW_OK) {
            break;
        }
    }

    if (offset > 0) {
        g_byte_array_remove_range(self->adapter, 0, offset);
    }
    return ret;
}

static gboolean vibez_aac_parse_sink_event(GstPad* pad, GstObject* parent, GstEvent* event) {
    VibezAacParse* self = (VibezAacParse*)parent;
    switch (GST_EVENT_TYPE(event)) {
    case GST_EVENT_STREAM_START:
        g_byte_array_set_size(self->adapter, 0);
        if (self->pending_segment) {
            gst_event_unref(self->pending_segment);
            self->pending_segment = NULL;
        }
        self->synced = FALSE;
        self->frames_pushed = 0;
        return gst_pad_event_default(pad, parent, event);
    case GST_EVENT_CAPS:
        gst_event_unref(event);
        return TRUE;
    case GST_EVENT_SEGMENT: {
        self->frames_pushed = 0;
        GstSegment seg;
        gst_segment_init(&seg, GST_FORMAT_TIME);
        GstEvent* tev = gst_event_new_segment(&seg);
        gst_event_set_seqnum(tev, gst_event_get_seqnum(event));
        gst_event_unref(event);
        if (self->caps_set) {
            return gst_pad_push_event(self->srcpad, tev);
        }
        if (self->pending_segment) gst_event_unref(self->pending_segment);
        self->pending_segment = tev;
        return TRUE;
    }
    case GST_EVENT_FLUSH_STOP:
        g_byte_array_set_size(self->adapter, 0);
        if (self->pending_segment) {
            gst_event_unref(self->pending_segment);
            self->pending_segment = NULL;
        }
        self->synced = FALSE;
        self->frames_pushed = 0;
        return gst_pad_event_default(pad, parent, event);
    case GST_EVENT_EOS:
        g_byte_array_set_size(self->adapter, 0);
        self->synced = FALSE;
        return gst_pad_event_default(pad, parent, event);
    default:
        return gst_pad_event_default(pad, parent, event);
    }
}

static GstStateChangeReturn vibez_aac_parse_change_state(GstElement* element, GstStateChange transition) {
    VibezAacParse* self = (VibezAacParse*)element;
    // Deactivate pads in parent_class first so any streaming thread in chain()
    // releases the pad stream lock before parser state is reset.
    GstStateChangeReturn ret = GST_ELEMENT_CLASS(vibez_aac_parse_parent_class)->change_state(element, transition);
    if (transition == GST_STATE_CHANGE_PAUSED_TO_READY || transition == GST_STATE_CHANGE_READY_TO_NULL) {
        GST_PAD_STREAM_LOCK(self->sinkpad);
        g_byte_array_set_size(self->adapter, 0);
        if (self->pending_segment) {
            gst_event_unref(self->pending_segment);
            self->pending_segment = NULL;
        }
        self->caps_set = FALSE;
        self->synced = FALSE;
        self->frames_pushed = 0;
        GST_PAD_STREAM_UNLOCK(self->sinkpad);
    }
    return ret;
}

static void vibez_aac_parse_finalize(GObject* object) {
    VibezAacParse* self = (VibezAacParse*)object;
    if (self->pending_segment) {
        gst_event_unref(self->pending_segment);
        self->pending_segment = NULL;
    }
    if (self->adapter) {
        g_byte_array_free(self->adapter, TRUE);
        self->adapter = NULL;
    }
    G_OBJECT_CLASS(vibez_aac_parse_parent_class)->finalize(object);
}

static void vibez_aac_parse_class_init(VibezAacParseClass* klass) {
    GObjectClass* gobject_class = G_OBJECT_CLASS(klass);
    GstElementClass* element_class = GST_ELEMENT_CLASS(klass);
    gobject_class->finalize = vibez_aac_parse_finalize;
    element_class->change_state = vibez_aac_parse_change_state;
    gst_element_class_add_static_pad_template(element_class, &vibez_aac_sink_tmpl);
    gst_element_class_add_static_pad_template(element_class, &vibez_aac_src_tmpl);
    gst_element_class_set_static_metadata(element_class,
        "Vibez AAC Parser", "Codec/Parser/Audio",
        "Embedded ADTS AAC frame parser", "vibez");
}

static void vibez_aac_parse_init(VibezAacParse* self) {
    self->adapter = g_byte_array_new();
    self->sinkpad = gst_pad_new_from_static_template(&vibez_aac_sink_tmpl, "sink");
    gst_pad_set_chain_function(self->sinkpad, vibez_aac_parse_chain);
    gst_pad_set_event_function(self->sinkpad, vibez_aac_parse_sink_event);
    gst_element_add_pad(GST_ELEMENT(self), self->sinkpad);

    self->srcpad = gst_pad_new_from_static_template(&vibez_aac_src_tmpl, "src");
    gst_pad_use_fixed_caps(self->srcpad);
    gst_element_add_pad(GST_ELEMENT(self), self->srcpad);
}

// ── Embedded GstElement: vibez_http_src ─────────────────────────────────────
// Connects to the local loopback HTTP stream server and streams the response
// body through coreelements' fdsrc, removing any dependency on souphttpsrc.

typedef struct {
    GstBin parent;
    GstElement* fdsrc;
    gchar* uri;
    int sock_fd;
} VibezHttpSrc;

typedef struct {
    GstBinClass parent_class;
} VibezHttpSrcClass;

static void vibez_http_src_uri_handler_init(gpointer g_iface, gpointer iface_data);
static GType vibez_http_src_get_type(void);

G_DEFINE_TYPE_WITH_CODE(VibezHttpSrc, vibez_http_src, GST_TYPE_BIN,
    G_IMPLEMENT_INTERFACE(GST_TYPE_URI_HANDLER, vibez_http_src_uri_handler_init))

static GstStaticPadTemplate vibez_http_src_tmpl = GST_STATIC_PAD_TEMPLATE(
    "src",
    GST_PAD_SRC,
    GST_PAD_ALWAYS,
    GST_STATIC_CAPS_ANY
);

static GstURIType vibez_http_src_uri_get_type(GType type) {
    return GST_URI_SRC;
}

static const gchar* const* vibez_http_src_uri_get_protocols(GType type) {
    static const gchar* protocols[] = {"http", NULL};
    return protocols;
}

static gchar* vibez_http_src_uri_get_uri(GstURIHandler* handler) {
    VibezHttpSrc* self = (VibezHttpSrc*)handler;
    GST_OBJECT_LOCK(self);
    gchar* r = g_strdup(self->uri);
    GST_OBJECT_UNLOCK(self);
    return r;
}

static gboolean vibez_uri_is_loopback_http(const gchar* uri) {
    if (!uri || strncmp(uri, "http://", 7) != 0) return FALSE;
    for (const gchar* q = uri; *q != '\0'; ++q) {
        if ((unsigned char)*q < 0x20 || (unsigned char)*q == 0x7f) return FALSE;
    }
    const gchar* hp = uri + 7;
    const gchar* auth_end = hp;
    while (*auth_end != '\0' && *auth_end != '/' && *auth_end != '?' && *auth_end != '#') {
        if (*auth_end == '@') return FALSE;
        auth_end++;
    }
    size_t auth_len = (size_t)(auth_end - hp);
    if (auth_len == 0 || auth_len >= 128) return FALSE;

    char hostport[128];
    memcpy(hostport, hp, auth_len);
    hostport[auth_len] = '\0';

    char* colon = strchr(hostport, ':');
    if (colon) {
        *colon = '\0';
        const char* port_str = colon + 1;
        if (port_str[0] == '\0') return FALSE;
        char* endptr = NULL;
        errno = 0;
        long port = strtol(port_str, &endptr, 10);
        if (errno != 0 || !endptr || *endptr != '\0' || port <= 0 || port > 65535) {
            return FALSE;
        }
    }
    return strcmp(hostport, "127.0.0.1") == 0 || g_ascii_strcasecmp(hostport, "localhost") == 0;
}

static gboolean vibez_http_src_uri_set_uri(GstURIHandler* handler, const gchar* uri, GError** error) {
    if (uri && !vibez_uri_is_loopback_http(uri)) {
        if (error) {
            g_set_error_literal(error, GST_URI_ERROR, GST_URI_ERROR_BAD_URI,
                "vibezhttpsrc handles only loopback http URIs");
        }
        return FALSE;
    }
    VibezHttpSrc* self = (VibezHttpSrc*)handler;
    GST_OBJECT_LOCK(self);
    g_free(self->uri);
    self->uri = g_strdup(uri);
    GST_OBJECT_UNLOCK(self);
    return TRUE;
}

static void vibez_http_src_uri_handler_init(gpointer g_iface, gpointer iface_data) {
    GstURIHandlerInterface* iface = (GstURIHandlerInterface*)g_iface;
    iface->get_type = vibez_http_src_uri_get_type;
    iface->get_protocols = vibez_http_src_uri_get_protocols;
    iface->get_uri = vibez_http_src_uri_get_uri;
    iface->set_uri = vibez_http_src_uri_set_uri;
}

enum {
    VIBEZ_HTTP_PROP_0,
    VIBEZ_HTTP_PROP_URI
};

static int vibez_connect_http_stream(const char* uri) {
    if (!uri) return -1;
    if (strncmp(uri, "http://", 7) != 0) return -1;
    const char* p = uri + 7;
    const char* slash = strchr(p, '/');
    const char* path = slash ? slash : "/";
    for (const char* q = path; *q != '\0'; ++q) {
        unsigned char ch = (unsigned char)*q;
        if (ch < 0x20 || ch == 0x7f || ch == ' ') {
            return -1;
        }
    }
    char hostport[128] = {0};
    size_t hp_len = slash ? (size_t)(slash - p) : strlen(p);
    if (hp_len == 0 || hp_len >= sizeof(hostport)) return -1;
    memcpy(hostport, p, hp_len);

    char host[64] = {0};
    long port = 80;
    char* colon = strchr(hostport, ':');
    if (colon) {
        *colon = '\0';
        const char* port_str = colon + 1;
        if (port_str[0] == '\0') return -1;
        char* endptr = NULL;
        errno = 0;
        port = strtol(port_str, &endptr, 10);
        if (errno != 0 || !endptr || *endptr != '\0' || port <= 0 || port > 65535) {
            return -1;
        }
        snprintf(host, sizeof(host), "%s", hostport);
    } else {
        snprintf(host, sizeof(host), "%s", hostport);
    }
    if (strcmp(host, "localhost") == 0) {
        snprintf(host, sizeof(host), "127.0.0.1");
    } else if (strcmp(host, "127.0.0.1") != 0) {
        return -1;
    }

    int fd = socket(AF_INET, SOCK_STREAM, 0);
    if (fd < 0) return -1;

    struct timeval tv;
    tv.tv_sec = 30;
    tv.tv_usec = 0;
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv));

    struct sockaddr_in sin;
    memset(&sin, 0, sizeof(sin));
    sin.sin_family = AF_INET;
    sin.sin_port = htons((uint16_t)port);
    if (inet_pton(AF_INET, host, &sin.sin_addr) <= 0) {
        close(fd);
        return -1;
    }
    if (connect(fd, (struct sockaddr*)&sin, sizeof(sin)) < 0) {
        close(fd);
        return -1;
    }

    gchar* req = g_strdup_printf(
        "GET %s HTTP/1.0\r\nHost: 127.0.0.1:%ld\r\nUser-Agent: vibez/2.0\r\nConnection: close\r\n\r\n",
        path, port);
    if (!req) {
        close(fd);
        return -1;
    }
    size_t req_len = strlen(req);
    size_t total_sent = 0;
    while (total_sent < req_len) {
        ssize_t sent = send(fd, req + total_sent, req_len - total_sent, 0);
        if (sent <= 0) {
            g_free(req);
            close(fd);
            return -1;
        }
        total_sent += (size_t)sent;
    }
    g_free(req);

    char hdr[4096];
    size_t hlen = 0;
    while (hlen < sizeof(hdr) - 1) {
        ssize_t n = recv(fd, &hdr[hlen], 1, 0);
        if (n <= 0) {
            close(fd);
            return -1;
        }
        hlen++;
        if (hlen >= 4 && memcmp(&hdr[hlen - 4], "\r\n\r\n", 4) == 0) {
            hdr[hlen] = '\0';
            if ((strncmp(hdr, "HTTP/1.0 200", 12) != 0 && strncmp(hdr, "HTTP/1.1 200", 12) != 0) ||
                (hdr[12] != ' ' && hdr[12] != '\r')) {
                close(fd);
                return -1;
            }
            // Upstream HLS retries / stall detection run up to ~30s in Go, so
            // give fdsrc more headroom than that to avoid blind -5 timeouts
            // before StreamServer reports the underlying failure.
            struct timeval stream_tv;
            stream_tv.tv_sec = 45;
            stream_tv.tv_usec = 0;
            setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &stream_tv, sizeof(stream_tv));
            return fd;
        }
    }
    close(fd);
    return -1;
}

static GstStateChangeReturn vibez_http_src_change_state(GstElement* element, GstStateChange transition) {
    VibezHttpSrc* self = (VibezHttpSrc*)element;
    if (!self->fdsrc) {
        return GST_STATE_CHANGE_FAILURE;
    }
    if (transition == GST_STATE_CHANGE_READY_TO_PAUSED) {
        if (self->sock_fd >= 0) {
            close(self->sock_fd);
            self->sock_fd = -1;
        }
        GST_OBJECT_LOCK(self);
        gchar* u = g_strdup(self->uri);
        GST_OBJECT_UNLOCK(self);

        int fd = vibez_connect_http_stream(u);
        g_free(u);
        if (fd < 0) {
            GST_ELEMENT_ERROR(self, RESOURCE, OPEN_READ, ("Failed to connect to local audio stream"), (NULL));
            return GST_STATE_CHANGE_FAILURE;
        }
        self->sock_fd = fd;
        g_object_set(G_OBJECT(self->fdsrc), "fd", fd, NULL);
    }

    GstStateChangeReturn ret = GST_ELEMENT_CLASS(vibez_http_src_parent_class)->change_state(element, transition);

    if ((transition == GST_STATE_CHANGE_READY_TO_PAUSED && ret == GST_STATE_CHANGE_FAILURE) ||
        transition == GST_STATE_CHANGE_PAUSED_TO_READY ||
        transition == GST_STATE_CHANGE_READY_TO_NULL) {
        if (self->sock_fd >= 0) {
            close(self->sock_fd);
            self->sock_fd = -1;
        }
    }
    return ret;
}

static void vibez_http_src_set_property(GObject* object, guint prop_id, const GValue* value, GParamSpec* pspec) {
    VibezHttpSrc* self = (VibezHttpSrc*)object;
    if (prop_id == VIBEZ_HTTP_PROP_URI) {
        vibez_http_src_uri_set_uri((GstURIHandler*)self, g_value_get_string(value), NULL);
    } else {
        G_OBJECT_WARN_INVALID_PROPERTY_ID(object, prop_id, pspec);
    }
}

static void vibez_http_src_get_property(GObject* object, guint prop_id, GValue* value, GParamSpec* pspec) {
    VibezHttpSrc* self = (VibezHttpSrc*)object;
    if (prop_id == VIBEZ_HTTP_PROP_URI) {
        g_value_take_string(value, vibez_http_src_uri_get_uri((GstURIHandler*)self));
    } else {
        G_OBJECT_WARN_INVALID_PROPERTY_ID(object, prop_id, pspec);
    }
}

static void vibez_http_src_finalize(GObject* object) {
    VibezHttpSrc* self = (VibezHttpSrc*)object;
    if (self->sock_fd >= 0) {
        close(self->sock_fd);
        self->sock_fd = -1;
    }
    g_free(self->uri);
    G_OBJECT_CLASS(vibez_http_src_parent_class)->finalize(object);
}

static void vibez_http_src_class_init(VibezHttpSrcClass* klass) {
    GObjectClass* gobject_class = G_OBJECT_CLASS(klass);
    GstElementClass* element_class = GST_ELEMENT_CLASS(klass);
    gobject_class->set_property = vibez_http_src_set_property;
    gobject_class->get_property = vibez_http_src_get_property;
    gobject_class->finalize = vibez_http_src_finalize;
    element_class->change_state = vibez_http_src_change_state;
    g_object_class_install_property(gobject_class, VIBEZ_HTTP_PROP_URI,
        g_param_spec_string("uri", "URI", "URI", NULL, G_PARAM_READWRITE | G_PARAM_STATIC_STRINGS));
    gst_element_class_add_static_pad_template(element_class, &vibez_http_src_tmpl);
    gst_element_class_set_static_metadata(element_class,
        "Vibez Loopback HTTP Source", "Source/Network",
        "Embedded HTTP client source", "vibez");
}

static void vibez_http_src_init(VibezHttpSrc* self) {
    self->sock_fd = -1;
    self->fdsrc = gst_element_factory_make("fdsrc", "inner-fdsrc");
    if (!self->fdsrc) return;
    gst_bin_add(GST_BIN(self), self->fdsrc);
    GstPad* target = gst_element_get_static_pad(self->fdsrc, "src");
    if (target) {
        GstPad* ghost = gst_ghost_pad_new("src", target);
        if (ghost) {
            gst_element_add_pad(GST_ELEMENT(self), ghost);
        }
        gst_object_unref(target);
    }
}
// AAC encoder delay: iTunes-encoded AAC starts with 2112 priming samples
// that ADTS has no field to describe, so the decoder plays them and every
// gapless join carries ~48 ms of near-silence. HE-AAC decoders add SBR delay
// on top; that part varies by decoder and is left alone.
#define VIBEZ_AAC_PRIMING 2112

// A start_seg stream begins mid-track (a seek), past the priming. Only the
// .aac streams carry AAC priming; library uploads are served as .mp3 or .m4a.
static gboolean vibez_uri_is_whole_track(const gchar* uri) {
    return uri && strstr(uri, ".aac") && !strstr(uri, "start_seg=");
}

// on_filter_event moves each whole-track stream's segment start past the
// priming, so the sink drops those samples. Runs on the streaming thread.
static GstPadProbeReturn on_filter_event(GstPad* pad, GstPadProbeInfo* info, gpointer user_data) {
    VibezGstState* st = (VibezGstState*)user_data;
    GstEvent* ev = GST_PAD_PROBE_INFO_EVENT(info);
    if (GST_EVENT_TYPE(ev) == GST_EVENT_STREAM_START) {
        g_mutex_lock(&st->mu);
        st->trim_cur = st->trim_next;
        st->trim_next = FALSE;
        st->cap_rate = 0;
        st->cap_channels = 0;
        st->cap_s16 = FALSE;
        st->cap_f32 = FALSE;
        g_mutex_unlock(&st->mu);
        return GST_PAD_PROBE_OK;
    }
    if (GST_EVENT_TYPE(ev) == GST_EVENT_CAPS) {
        GstCaps* caps = NULL;
        gst_event_parse_caps(ev, &caps);
        gint rate = 0, channels = 0;
        gboolean is_s16 = FALSE, is_f32 = FALSE;
        vibez_parse_audio_caps(caps, &rate, &channels, &is_s16, &is_f32);
        g_mutex_lock(&st->mu);
        st->cap_rate = rate;
        st->cap_channels = channels;
        st->cap_s16 = is_s16;
        st->cap_f32 = is_f32;
        g_mutex_unlock(&st->mu);
        return GST_PAD_PROBE_OK;
    }
    if (GST_EVENT_TYPE(ev) != GST_EVENT_SEGMENT)
        return GST_PAD_PROBE_OK;

    const GstSegment* seg = NULL;
    gst_event_parse_segment(ev, &seg);
    // A base of zero is a fresh start (new URI or flush), even for a stream
    // that is not trimmed, such as a seek's start_seg stream.
    g_mutex_lock(&st->mu);
    if (seg->base == 0) st->trimmed = 0;
    gboolean should_trim = st->trim_cur;
    if (!should_trim) {
        g_mutex_unlock(&st->mu);
        return GST_PAD_PROBE_OK;
    }
    gint rate = st->cap_rate;
    if (rate <= 0) {
        GstCaps* caps = gst_pad_get_current_caps(pad);
        if (caps) {
            gint ch = 0;
            gboolean s16 = FALSE, f32 = FALSE;
            vibez_parse_audio_caps(caps, &rate, &ch, &s16, &f32);
            gst_caps_unref(caps);
        }
    }
    if (seg->format != GST_FORMAT_TIME || rate <= 0) {
        g_mutex_unlock(&st->mu);
        return GST_PAD_PROBE_OK;
    }
    st->trim_cur = FALSE;

    GstSegment s2;
    gst_segment_copy_into(seg, &s2);
    guint64 delay = gst_util_uint64_scale_int(VIBEZ_AAC_PRIMING, GST_SECOND, rate);
    // Upstream places each gapless stream at the untrimmed end of the
    // previous one, so pull it back by everything cut so far.
    s2.base -= MIN(s2.base, st->trimmed);
    st->trimmed += delay;
    g_mutex_unlock(&st->mu);
    s2.start += delay;
    if (s2.position < s2.start) s2.position = s2.start;
    GstEvent* nev = gst_event_new_segment(&s2);
    gst_event_set_seqnum(nev, gst_event_get_seqnum(ev));
    gst_event_unref(ev);
    GST_PAD_PROBE_INFO_DATA(info) = nev;
    return GST_PAD_PROBE_OK;
}

static void on_about_to_finish(GstElement* playbin, gpointer user_data) {
    VibezGstState* st = (VibezGstState*)user_data;
    if (!st) return;
    gchar* uri = NULL;
    g_mutex_lock(&st->mu);
    if (st->next_uri && st->next_uri[0] != '\0') {
        uri = st->next_uri;
        st->next_uri = NULL;
    }
    if (uri) st->trim_next = vibez_uri_is_whole_track(uri);
    g_mutex_unlock(&st->mu);
    if (!uri) return;

    g_object_set(G_OBJECT(playbin), "uri", uri, NULL);
    GstStructure* s = gst_structure_new("vibez-about-to-finish",
        "uri", G_TYPE_STRING, uri, NULL);
    gst_element_post_message(playbin, gst_message_new_application(GST_OBJECT(playbin), s));
    g_free(uri);
}

static VibezGstState* vibez_gst_state_new(void) {
    VibezGstState* st = g_new0(VibezGstState, 1);
    g_mutex_init(&st->mu);
    return st;
}

static void vibez_gst_state_set_next_uri(VibezGstState* st, const char* uri) {
    if (!st) return;
    g_mutex_lock(&st->mu);
    g_free(st->next_uri);
    st->next_uri = (uri && uri[0] != '\0') ? g_strdup(uri) : NULL;
    g_mutex_unlock(&st->mu);
}

static void vibez_gst_state_free(VibezGstState* st) {
    if (!st) return;
    g_mutex_lock(&st->mu);
    g_free(st->next_uri);
    st->next_uri = NULL;
    g_mutex_unlock(&st->mu);
    g_mutex_clear(&st->mu);
    g_free(st);
}
static int vibez_gst_has_element(const char* name) {
    GstElementFactory* f = gst_element_factory_find(name);
    if (f) {
        gst_object_unref(f);
        return 1;
    }
    return 0;
}

static void vibez_gst_set_element_rank(const char* name, int rank) {
    GstElementFactory* f = gst_element_factory_find(name);
    if (f) {
        gst_plugin_feature_set_rank(GST_PLUGIN_FEATURE(f), (guint)rank);
        gst_object_unref(f);
    }
}

static int vibez_gst_get_element_rank(const char* name) {
    GstElementFactory* f = gst_element_factory_find(name);
    if (!f) return -1;
    guint r = gst_plugin_feature_get_rank(GST_PLUGIN_FEATURE(f));
    gst_object_unref(f);
    return (int)r;
}

static void vibez_gst_init(void) {
    if (!gst_is_initialized())
        gst_init(NULL, NULL);
    // vibezaacparse outranks aacparse (PRIMARY + 1). aacparse stays in
    // lost-sync mode after a stream starts and drops a whole frame whenever a
    // read ends a few bytes into the next ADTS header, which loses several
    // 23 ms frames at the start of every track. Our stream always comes from
    // our own server as clean ADTS, which vibezaacparse frames exactly.
    gst_element_register(NULL, "vibezaacparse", GST_RANK_PRIMARY + 2, vibez_aac_parse_get_type());
    // Prefer vibezhttpsrc over souphttpsrc for local loopback streams so GStreamer
    // does not dlopen libgstsoup/libsoup/libgnutls/libsqlite3 on the loopback path.
    gst_element_register(NULL, "vibezhttpsrc", GST_RANK_PRIMARY + 1, vibez_http_src_get_type());
    // Disable remote HTTP sources and adaptive playlist demuxers so GStreamer
    // can never issue outbound network requests or parse nested remote manifests.
    const char* disabled[] = {"hlsdemux", "dashdemux", "mssdemux", "souphttpsrc", "curlhttpsrc", "neonhttpsrc", NULL};
    for (int i = 0; disabled[i] != NULL; i++) {
        vibez_gst_set_element_rank(disabled[i], GST_RANK_NONE);
    }
}

static int vibez_gst_has_aac_decoder(void) {
    const char* candidates[] = {"avdec_aac", "faad", "fdkaacdec", NULL};
    for (int i = 0; candidates[i] != NULL; i++) {
        if (vibez_gst_has_element(candidates[i])) {
            return 1;
        }
    }
    return 0;
}

// on_filter_buffer applies the built-in 10-band biquad equalizer when
// gstreamer1.0-plugins-good's equalizer-10bands is not installed.
static GstPadProbeReturn on_filter_buffer(GstPad* pad, GstPadProbeInfo* info, gpointer user_data) {
    VibezGstState* st = (VibezGstState*)user_data;
    if (!st || !g_atomic_int_get(&st->eq_active)) {
        return GST_PAD_PROBE_OK;
    }
    GstBuffer* buf = GST_PAD_PROBE_INFO_BUFFER(info);
    if (!buf) return GST_PAD_PROBE_OK;

    g_mutex_lock(&st->mu);
    gint rate = st->cap_rate;
    gint channels = st->cap_channels;
    gboolean is_s16 = st->cap_s16;
    gboolean is_f32 = st->cap_f32;
    if (rate <= 0 && pad) {
        GstCaps* caps = gst_pad_get_current_caps(pad);
        if (caps) {
            vibez_parse_audio_caps(caps, &rate, &channels, &is_s16, &is_f32);
            gst_caps_unref(caps);
            st->cap_rate = rate;
            st->cap_channels = channels;
            st->cap_s16 = is_s16;
            st->cap_f32 = is_f32;
        }
    }
    if (rate <= 0 || channels <= 0 || channels > 2 || (!is_s16 && !is_f32)) {
        g_mutex_unlock(&st->mu);
        return GST_PAD_PROBE_OK;
    }

    if (st->eq_ver != st->eq_seen || st->eq_rate != rate) {
        int n_active = 0;
        for (int b = 0; b < VIBEZ_EQ_BANDS; b++) {
            vibez_biquad_design(&st->eq_bank[b], (double)rate, vibez_eq_freqs[b], st->eq_gains[b]);
            if (st->eq_bank[b].active) {
                st->active_bands[n_active++] = b;
            }
        }
        st->n_active_bands = n_active;
        st->eq_seen = st->eq_ver;
        st->eq_rate = rate;
    }
    int n_active = st->n_active_bands;
    if (n_active == 0) {
        g_mutex_unlock(&st->mu);
        return GST_PAD_PROBE_OK;
    }

    buf = gst_buffer_make_writable(buf);
    GST_PAD_PROBE_INFO_DATA(info) = buf;
    GstMapInfo map;
    if (gst_buffer_map(buf, &map, GST_MAP_READWRITE)) {
        if (is_s16) {
            gint16* samples = (gint16*)map.data;
            size_t frames = map.size / (sizeof(gint16) * (size_t)channels);
            for (size_t f = 0; f < frames; f++) {
                for (int c = 0; c < channels; c++) {
                    double x = (double)samples[f * (size_t)channels + (size_t)c];
                    for (int bi = 0; bi < n_active; bi++) {
                        x = vibez_biquad_run(&st->eq_bank[st->active_bands[bi]], x, c);
                    }
                    if (!isfinite(x)) x = 0.0;
                    if (x > 32767.0) x = 32767.0;
                    if (x < -32768.0) x = -32768.0;
                    samples[f * (size_t)channels + (size_t)c] = (gint16)x;
                }
            }
        } else if (is_f32) {
            gfloat* samples = (gfloat*)map.data;
            size_t frames = map.size / (sizeof(gfloat) * (size_t)channels);
            for (size_t f = 0; f < frames; f++) {
                for (int c = 0; c < channels; c++) {
                    double x = (double)samples[f * (size_t)channels + (size_t)c];
                    if (!isfinite(x)) x = 0.0;
                    for (int bi = 0; bi < n_active; bi++) {
                        x = vibez_biquad_run(&st->eq_bank[st->active_bands[bi]], x, c);
                    }
                    if (!isfinite(x)) x = 0.0;
                    if (x > 1.0) x = 1.0;
                    if (x < -1.0) x = -1.0;
                    samples[f * (size_t)channels + (size_t)c] = (gfloat)x;
                }
            }
        }
        gst_buffer_unmap(buf, &map);
    }
    g_mutex_unlock(&st->mu);
    return GST_PAD_PROBE_OK;
}

// on_avdemux_aiff_no_more_pads handles GStreamer's demuxer removal race when
// avdemux_aiff rejects an unsupported (24/32-bit) AIFF stream: avdemux_aiff
// emits no-more-pads with 0 source pads and races its task thread's EOS error
// against decodebin/parsebin teardown, which can silently discard the error.
// Posting the error on the top-level playbin guarantees the pipeline bus
// receives it deterministically.
static void on_avdemux_aiff_no_more_pads(GstElement* elem, gpointer user_data) {
    GstElement* playbin = (GstElement*)user_data;
    if (!elem || !playbin) return;
    GST_OBJECT_LOCK(elem);
    guint16 nsrc = elem->numsrcpads;
    GST_OBJECT_UNLOCK(elem);
    if (nsrc == 0) {
        GError* err = g_error_new_literal(GST_STREAM_ERROR, GST_STREAM_ERROR_DEMUX,
            "Internal data stream error.");
        GstMessage* msg = gst_message_new_error(GST_OBJECT(playbin), err,
            "avdemux_aiff: no supported audio stream");
        gst_element_post_message(playbin, msg);
        g_error_free(err);
    }
}

static void on_deep_element_added(GstBin* bin, GstBin* sub_bin, GstElement* elem, gpointer user_data) {
    (void)sub_bin;
    (void)user_data;
    if (!elem || !bin) return;
    gchar* name = gst_element_get_name(elem);
    if (name) {
        if (g_str_has_prefix(name, "avdemux_aiff")) {
            g_signal_connect(elem, "no-more-pads",
                G_CALLBACK(on_avdemux_aiff_no_more_pads), (gpointer)bin);
        }
        g_free(name);
    }
}

// vibez_gst_new creates a playbin pipeline (falling back to playbin3), and
// attaches a 10-band equalizer audio-filter when gstreamer1.0-plugins-good is
// installed (an identity filter with embedded biquad DSP otherwise, to carry
// both the priming trim and the 10-band EQ). playbin is preferred over playbin3
// because GStreamer's uridecodebin3/decodebin3 can stall READY->PAUSED and miss
// gapless about-to-finish transitions under single-core contention.
static GstElement* vibez_gst_new(GstElement** eqOut, VibezGstState* st) {
    GstElement* p = gst_element_factory_make("playbin", "vibez-audio");
    if (!p) p = gst_element_factory_make("playbin3", "vibez-audio");
    if (p) {
        // Audio-only playback flags (GST_PLAY_FLAG_AUDIO | GST_PLAY_FLAG_SOFT_VOLUME)
        // skip video/subtitle/vis/deinterlace bins even when files embed cover art.
        GObjectClass* klass = G_OBJECT_GET_CLASS(p);
        if (g_object_class_find_property(klass, "flags") != NULL) {
            g_object_set(G_OBJECT(p), "flags", (guint)(0x02 | 0x10), NULL);
        }
        if (g_object_class_find_property(klass, "buffer-size") != NULL) {
            g_object_set(G_OBJECT(p), "buffer-size", (gint)(256 * 1024), NULL);
        }
        g_signal_connect(p, "about-to-finish", G_CALLBACK(on_about_to_finish), (gpointer)st);
        g_signal_connect(p, "deep-element-added", G_CALLBACK(on_deep_element_added), NULL);
        const char* null_env = getenv("VIBEZ_NULL_AUDIO");
        if (null_env && strcmp(null_env, "1") == 0) {
            GstElement* fake = gst_element_factory_make("fakesink", "vibez-nullsink");
            if (fake) {
                g_object_set(G_OBJECT(fake), "sync", (gboolean)TRUE, NULL);
                g_object_set(G_OBJECT(p), "audio-sink", fake, NULL);
            }
        } else if (!vibez_gst_has_element("autoaudiosink")) {
            // autoaudiosink ships in gst-plugins-good (libgstautodetect). When
            // it is absent, explicitly select pipewiresink, pulsesink, or
            // alsasink (which ships in gst-plugins-base).
            const char* sinks[] = {"pipewiresink", "pulsesink", "alsasink", NULL};
            for (int i = 0; sinks[i] != NULL; i++) {
                GstElement* sink = gst_element_factory_make(sinks[i], "vibez-sink");
                if (sink) {
                    g_object_set(G_OBJECT(p), "audio-sink", sink, NULL);
                    break;
                }
            }
        }
        GstElement* filter = NULL;
        if (eqOut) {
            filter = gst_element_factory_make("equalizer-10bands", "vibez-eq");
            *eqOut = filter;
        }
        // When equalizer-10bands is unavailable, identity carries both the
        // priming trim event probe and the embedded 10-band biquad buffer probe.
        gboolean use_embedded_eq = (filter == NULL);
        if (!filter) filter = gst_element_factory_make("identity", "vibez-filter");
        if (filter) {
            g_object_set(G_OBJECT(p), "audio-filter", filter, NULL);
            GstPad* sp = gst_element_get_static_pad(filter, "sink");
            if (sp) {
                gst_pad_add_probe(sp, GST_PAD_PROBE_TYPE_EVENT_DOWNSTREAM, on_filter_event, st, NULL);
                if (use_embedded_eq) {
                    gst_pad_add_probe(sp, GST_PAD_PROBE_TYPE_BUFFER, on_filter_buffer, st, NULL);
                }
                gst_object_unref(sp);
            }
        }
    }
    return p;
}

static void vibez_gst_set_eq_band(GstElement* eq, VibezGstState* st, gint idx, gdouble gain) {
    if (idx < 0 || idx >= VIBEZ_EQ_BANDS) return;
    if (!isfinite(gain)) gain = 0.0;
    if (gain < -24.0) gain = -24.0;
    if (gain > 12.0) gain = 12.0;
    if (st) {
        g_mutex_lock(&st->mu);
        st->eq_gains[idx] = gain;
        st->eq_ver++;
        gint any = 0;
        for (int b = 0; b < VIBEZ_EQ_BANDS; b++) {
            if (isfinite(st->eq_gains[b]) && fabs(st->eq_gains[b]) >= 0.01) {
                any = 1;
                break;
            }
        }
        if (!any) {
            // Clear biquad delay lines immediately because the flat-EQ bypass
            // skips on_filter_buffer, so stale filter state would otherwise
            // ring when any band is re-enabled later.
            for (int b = 0; b < VIBEZ_EQ_BANDS; b++) {
                st->eq_bank[b].active = FALSE;
                st->eq_bank[b].z1[0] = st->eq_bank[b].z1[1] = 0.0;
                st->eq_bank[b].z2[0] = st->eq_bank[b].z2[1] = 0.0;
            }
            st->n_active_bands = 0;
        }
        g_atomic_int_set(&st->eq_active, any);
        g_mutex_unlock(&st->mu);
    }
    if (eq) {
        char prop[8];
        g_snprintf(prop, sizeof(prop), "band%d", idx);
        g_object_set(G_OBJECT(eq), prop, gain, NULL);
    }
}

// vibez_gst_run_eq_probe drives on_filter_event(CAPS) and on_filter_buffer on a
// real GstPad + 1024-frame S16LE stereo GstBuffer for testing and benchmarking.
// Returns non-zero if any output sample changed relative to input.
static int vibez_gst_run_eq_probe(const double* gains, int num_gains, int iters) {
    vibez_gst_init();
    VibezGstState* st = vibez_gst_state_new();
    for (int i = 0; i < num_gains && i < VIBEZ_EQ_BANDS; i++) {
        vibez_gst_set_eq_band(NULL, st, i, gains[i]);
    }
    GstPad* pad = gst_pad_new("sink", GST_PAD_SINK);
    GstCaps* caps = gst_caps_new_simple("audio/x-raw",
        "format", G_TYPE_STRING, "S16LE",
        "rate", G_TYPE_INT, 44100,
        "channels", G_TYPE_INT, 2,
        NULL);
    gst_pad_set_active(pad, TRUE);
    GstEvent* caps_ev = gst_event_new_caps(caps);
    GstPadProbeInfo ev_info = {0};
    ev_info.type = GST_PAD_PROBE_TYPE_EVENT_DOWNSTREAM;
    ev_info.data = caps_ev;
    on_filter_event(pad, &ev_info, st);
    // Also attach sticky caps to pad so fallback gst_pad_get_current_caps works too.
    gst_pad_store_sticky_event(pad, caps_ev);
    gst_event_unref(caps_ev);
    gst_caps_unref(caps);

    const size_t nbytes = 1024 * 2 * sizeof(gint16);
    GstBuffer* buf = gst_buffer_new_allocate(NULL, nbytes, NULL);
    GstMapInfo map;
    if (gst_buffer_map(buf, &map, GST_MAP_WRITE)) {
        gint16* s = (gint16*)map.data;
        for (size_t i = 0; i < 2048; i++) {
            s[i] = (gint16)((i % 2 == 0) ? 1000 : -1000);
        }
        gst_buffer_unmap(buf, &map);
    }

    GstPadProbeInfo buf_info = {0};
    buf_info.type = GST_PAD_PROBE_TYPE_BUFFER;
    buf_info.data = buf;
    for (int i = 0; i < iters; i++) {
        on_filter_buffer(pad, &buf_info, st);
    }

    int changed = 0;
    buf = (GstBuffer*)buf_info.data;
    if (gst_buffer_map(buf, &map, GST_MAP_READ)) {
        const gint16* s = (const gint16*)map.data;
        for (size_t i = 0; i < 2048; i++) {
            gint16 orig = (gint16)((i % 2 == 0) ? 1000 : -1000);
            if (s[i] != orig) {
                changed = 1;
                break;
            }
        }
        gst_buffer_unmap(buf, &map);
    }

    gst_buffer_unref(buf);
    gst_object_unref(pad);
    vibez_gst_state_free(st);
    return changed;
}

// vibez_gst_test_eq_flat_reset_peak drives a 60 Hz tone through active EQ,
// flattens all bands, re-enables EQ, and feeds silence; returns peak abs sample.
static int vibez_gst_test_eq_flat_reset_peak(void) {
    vibez_gst_init();
    VibezGstState* st = vibez_gst_state_new();
    GstPad* pad = gst_pad_new("sink", GST_PAD_SINK);
    GstCaps* caps = gst_caps_new_simple("audio/x-raw",
        "format", G_TYPE_STRING, "S16LE",
        "rate", G_TYPE_INT, 44100,
        "channels", G_TYPE_INT, 2,
        NULL);
    gst_pad_set_active(pad, TRUE);
    GstEvent* caps_ev = gst_event_new_caps(caps);
    GstPadProbeInfo ev_info = {0};
    ev_info.type = GST_PAD_PROBE_TYPE_EVENT_DOWNSTREAM;
    ev_info.data = caps_ev;
    on_filter_event(pad, &ev_info, st);
    gst_pad_store_sticky_event(pad, caps_ev);
    gst_event_unref(caps_ev);
    gst_caps_unref(caps);

    // 1. Prime biquad delay lines with a 60 Hz tone and +6 dB on two low bands.
    vibez_gst_set_eq_band(NULL, st, 0, 6.0);
    vibez_gst_set_eq_band(NULL, st, 1, 6.0);
    const size_t frames = 1024;
    const size_t nbytes = frames * 2 * sizeof(gint16);
    GstBuffer* tone = gst_buffer_new_allocate(NULL, nbytes, NULL);
    GstMapInfo map;
    if (gst_buffer_map(tone, &map, GST_MAP_WRITE)) {
        gint16* s = (gint16*)map.data;
        for (size_t f = 0; f < frames; f++) {
            gint16 v = (gint16)(20000.0 * sin(2.0 * 3.14159265358979323846 * 60.0 * (double)f / 44100.0));
            s[f * 2] = v;
            s[f * 2 + 1] = v;
        }
        gst_buffer_unmap(tone, &map);
    }
    GstPadProbeInfo info = {0};
    info.type = GST_PAD_PROBE_TYPE_BUFFER;
    info.data = tone;
    on_filter_buffer(pad, &info, st);
    gst_buffer_unref((GstBuffer*)info.data);

    // 2. Flatten EQ, pass a buffer through bypass, then re-enable +6 dB.
    for (int b = 0; b < VIBEZ_EQ_BANDS; b++) {
        vibez_gst_set_eq_band(NULL, st, b, 0.0);
    }
    GstBuffer* silence = gst_buffer_new_allocate(NULL, nbytes, NULL);
    if (gst_buffer_map(silence, &map, GST_MAP_WRITE)) {
        memset(map.data, 0, map.size);
        gst_buffer_unmap(silence, &map);
    }
    info.data = silence;
    on_filter_buffer(pad, &info, st);

    vibez_gst_set_eq_band(NULL, st, 0, 6.0);
    vibez_gst_set_eq_band(NULL, st, 1, 6.0);
    on_filter_buffer(pad, &info, st);

    int peak = 0;
    GstBuffer* out = (GstBuffer*)info.data;
    if (gst_buffer_map(out, &map, GST_MAP_READ)) {
        const gint16* s = (const gint16*)map.data;
        for (size_t i = 0; i < frames * 2; i++) {
            int a = abs((int)s[i]);
            if (a > peak) peak = a;
        }
        gst_buffer_unmap(out, &map);
    }
    gst_buffer_unref(out);
    gst_object_unref(pad);
    vibez_gst_state_free(st);
    return peak;
}

static void vibez_gst_set_uri(GstElement* p, VibezGstState* st, const char* uri) {
    // Use READY (not NULL) to release the current media while keeping the
    // pipeline and its PipeWire/PulseAudio connection alive. Going to NULL
    // would tear down the audio sink and create a new OS-level player entry
    // on every track change, causing dozens of stale entries in notification
    // centres that track MPRIS/PipeWire streams. When the pipeline is still in
    // NULL (initial load), leave it in NULL until the URI is set so the
    // pipeline does not enter READY with an empty URI.
    GST_OBJECT_LOCK(p);
    GstState cur = GST_STATE(p);
    GstState pend = GST_STATE_PENDING(p);
    GST_OBJECT_UNLOCK(p);
    if (cur > GST_STATE_READY || pend > GST_STATE_READY) {
        gst_element_set_state(p, GST_STATE_READY);
    }
    g_mutex_lock(&st->mu);
    st->trim_next = vibez_uri_is_whole_track(uri);
    for (int b = 0; b < VIBEZ_EQ_BANDS; b++) {
        st->eq_bank[b].z1[0] = st->eq_bank[b].z1[1] = 0.0;
        st->eq_bank[b].z2[0] = st->eq_bank[b].z2[1] = 0.0;
    }
    g_mutex_unlock(&st->mu);
    g_object_set(G_OBJECT(p), "uri", uri, NULL);
}

static void vibez_gst_play(GstElement* p)  { gst_element_set_state(p, GST_STATE_PLAYING); }
static void vibez_gst_pause(GstElement* p) { gst_element_set_state(p, GST_STATE_PAUSED);  }
static void vibez_gst_stop(GstElement* p)  { gst_element_set_state(p, GST_STATE_NULL);    }

static void vibez_gst_seek(GstElement* p, gint64 pos_ns) {
    const GstSeekFlags flags = (GstSeekFlags)(GST_SEEK_FLAG_FLUSH | GST_SEEK_FLAG_KEY_UNIT);
    if (gst_element_seek_simple(p, GST_FORMAT_TIME, flags, pos_ns)) return;
    // A pipeline that is still opening its file refuses to seek. Wait for it.
    gst_element_get_state(p, NULL, NULL, GST_SECOND);
    gst_element_seek_simple(p, GST_FORMAT_TIME, flags, pos_ns);
}

static void vibez_gst_set_volume(GstElement* p, gdouble v) {
    g_object_set(G_OBJECT(p), "volume", v, NULL);
}

static gint64 vibez_gst_position(GstElement* p) {
    gint64 v = GST_CLOCK_TIME_NONE;
    gst_element_query_position(p, GST_FORMAT_TIME, &v);
    return v;
}

static gint64 vibez_gst_duration(GstElement* p) {
    gint64 v = GST_CLOCK_TIME_NONE;
    gst_element_query_duration(p, GST_FORMAT_TIME, &v);
    return v;
}

// vibez_gst_wait_bus blocks until a relevant message arrives on bus or the bus
// begins flushing. Returns the GstMessageType (0 = flushing/unavailable, -1 = ignored).
// For ERROR or APPLICATION messages, *strOut is set to a g_strdup'd string (caller frees).
static gint vibez_gst_wait_bus(GstElement* p, GstBus* bus, gchar** strOut) {
    if (!p || !bus) return 0;
    GstMessage* msg = gst_bus_timed_pop_filtered(
        bus,
        GST_CLOCK_TIME_NONE,
        (GstMessageType)(GST_MESSAGE_EOS | GST_MESSAGE_ERROR | GST_MESSAGE_APPLICATION | GST_MESSAGE_STREAM_START)
    );
    if (!msg) return 0;
    gint t = (gint)GST_MESSAGE_TYPE(msg);
    if (t == (gint)GST_MESSAGE_STREAM_START) {
        if (GST_MESSAGE_SRC(msg) != GST_OBJECT(p)) {
            t = -1; // ignore internal child element stream-start
        }
    } else if (t == (gint)GST_MESSAGE_APPLICATION && strOut) {
        const GstStructure* s = gst_message_get_structure(msg);
        if (s && gst_structure_has_name(s, "vibez-about-to-finish")) {
            const gchar* u = gst_structure_get_string(s, "uri");
            if (u) *strOut = g_strdup(u);
        } else {
            t = -1;
        }
    } else if (t == (gint)GST_MESSAGE_ERROR && strOut) {
        GError* e = NULL;
        gchar* dbg = NULL;
        gst_message_parse_error(msg, &e, &dbg);
        if (e) {
            if (dbg && dbg[0] != '\0') {
                *strOut = g_strdup_printf("%s [%s]", e->message, dbg);
            } else {
                *strOut = g_strdup(e->message);
            }
            g_error_free(e);
        }
        g_free(dbg);
    }
    gst_message_unref(msg);
    return t;
}

static void vibez_gst_wake_bus(GstBus* bus) {
    if (!bus) return;
    gst_bus_set_flushing(bus, FALSE);
    GstStructure* s = gst_structure_new_empty("vibez-bus-wake");
    GstMessage* msg = gst_message_new_application(NULL, s);
    if (msg) {
        gst_bus_post(bus, msg);
    }
}

static void vibez_gst_unref_bus(GstBus* bus) {
    if (bus) gst_object_unref(bus);
}

static void vibez_gst_free(gchar* s) { g_free(s); }

static void vibez_gst_destroy(GstElement* p) {
    gst_element_set_state(p, GST_STATE_NULL);
    gst_object_unref(p);
}
*/
import "C"

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/simone-vibes/vibez/internal/provider"
)

const aacDecoderHelp = "install gstreamer1.0-libav or gstreamer1.0-plugins-bad (Debian/Ubuntu) / gst-libav or gst-plugins-bad (Arch/Fedora)"

const aiffParserHelp = "24/32-bit AIFF playback needs aiffparse: install gstreamer1.0-plugins-bad (Debian/Ubuntu) / gst-plugins-bad (Arch/Fedora)"

var once sync.Once

// Player wraps a GStreamer playbin pipeline for URI-based audio playback.
type Player struct {
	mu            sync.Mutex
	pipeline      *C.GstElement
	bus           *C.GstBus
	eq            *C.GstElement
	st            *C.VibezGstState
	committedURI  string
	onEOS         func()
	onError       func(error)
	onStreamStart func(string)
	stop          chan struct{}
	busWake       chan struct{}
	cbCh          chan func()
	destroyOnce   sync.Once
	wg            sync.WaitGroup
	cbWg          sync.WaitGroup
}

const (
	gstMsgApplication = int(C.GST_MESSAGE_APPLICATION)
	gstMsgStreamStart = int(C.GST_MESSAGE_STREAM_START)
	gstMsgEOS         = int(C.GST_MESSAGE_EOS)
	gstMsgError       = int(C.GST_MESSAGE_ERROR)
)

var (
	gstFailNewPipeline bool
	gstHasAACDecoder   = func() bool { return C.vibez_gst_has_aac_decoder() != 0 }
	gstHasElement      = hasElement
	gstWaitBus         = func(p *Player) (int, string) {
		var strOut *C.gchar
		t := int(C.vibez_gst_wait_bus(p.pipeline, p.bus, &strOut)) //nolint:gocritic // false positive: CGO AST confuses dupSubExpr
		var s string
		if strOut != nil {
			s = C.GoString((*C.char)(unsafe.Pointer(strOut)))
			C.vibez_gst_free(strOut)
		}
		return t, s
	}
)

// New initialises GStreamer once and returns a ready Player.
func New() (*Player, error) {
	once.Do(func() { C.vibez_gst_init() })
	st := C.vibez_gst_state_new()
	p := &Player{
		st:   st,
		stop: make(chan struct{}),
		cbCh: make(chan func(), 16),
	}

	var eq *C.GstElement
	var pl *C.GstElement
	if !gstFailNewPipeline {
		pl = C.vibez_gst_new(&eq, st) //nolint:gocritic // CGO wrapper triggers false-positive dupSubExpr
	}
	if pl == nil {
		C.vibez_gst_state_free(st)
		return nil, fmt.Errorf("gst: playbin3/playbin element unavailable — is gstreamer1.0-plugins-base installed?")
	}
	p.busWake = make(chan struct{}, 1)
	p.bus = C.gst_element_get_bus(pl)
	p.pipeline = pl
	p.eq = eq
	p.cbWg.Add(1)
	go p.callbackLoop()
	p.wg.Add(1)
	go p.busLoop()
	return p, nil
}

// EnsureAACDecoder verifies that a GStreamer AAC decoder plugin (avdec_aac,
// faad, or fdkaacdec) is installed for Apple Music AAC streaming. HTTP source
// handling and ADTS frame parsing have embedded fallbacks (vibezhttpsrc and
// vibezaacparse) so gstreamer1.0-plugins-good is not required.
func EnsureAACDecoder() error {
	once.Do(func() { C.vibez_gst_init() })
	if !gstHasAACDecoder() {
		return fmt.Errorf("gst: no GStreamer AAC decoder plugin found — %s", aacDecoderHelp)
	}
	return nil
}

func setElementRank(name string, rank int) {
	once.Do(func() { C.vibez_gst_init() })
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	C.vibez_gst_set_element_rank(cs, C.int(rank))
}

func getElementRank(name string) int {
	once.Do(func() { C.vibez_gst_init() })
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return int(C.vibez_gst_get_element_rank(cs))
}

func runEmbeddedEQProbe(gains []float64, iters int) bool {
	var cGains [10]C.double
	for i := range min(len(gains), len(cGains)) {
		cGains[i] = C.double(gains[i])
	}
	return C.vibez_gst_run_eq_probe(&cGains[0], C.int(len(cGains)), C.int(iters)) != 0
}

func runEmbeddedEQFlatResetPeak() int {
	return int(C.vibez_gst_test_eq_flat_reset_peak())
}

func hasElement(name string) bool {
	once.Do(func() { C.vibez_gst_init() })
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return C.vibez_gst_has_element(cs) != 0
}

func uriIsLoopbackHTTP(uri string) bool {
	if strings.ContainsRune(uri, 0) {
		return false
	}
	cs := C.CString(uri)
	defer C.free(unsafe.Pointer(cs))
	return C.vibez_uri_is_loopback_http(cs) != 0
}

func isAllowedPlayURI(raw string) bool {
	if raw == "" {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "file":
		return (u.Host == "" || strings.EqualFold(u.Host, "localhost")) && u.Path != ""
	case "http":
		host := u.Hostname()
		if host != "127.0.0.1" && !strings.EqualFold(host, "localhost") {
			return false
		}
		if port := u.Port(); port != "" {
			n, perr := strconv.Atoi(port)
			if perr != nil || n < 1 || n > 65535 {
				return false
			}
			if u.Host != host+":"+port {
				return false
			}
		} else if u.Host != host {
			return false
		}
		return uriIsLoopbackHTTP(raw)
	default:
		return false
	}
}

// OnEOS registers a callback fired (in the callback worker) when the stream ends.
func (p *Player) OnEOS(fn func()) {
	p.mu.Lock()
	p.onEOS = fn
	p.mu.Unlock()
}

// OnError registers a callback fired (in a goroutine) on pipeline error.
func (p *Player) OnError(fn func(error)) {
	p.mu.Lock()
	p.onError = fn
	p.mu.Unlock()
}

// OnStreamStart registers a callback fired (in a goroutine) with the URI of the
// gaplessly queued track when it begins playing.
func (p *Player) OnStreamStart(fn func(string)) {
	p.mu.Lock()
	p.onStreamStart = fn
	p.mu.Unlock()
}

// SetNextURI pre-stages the next URI to be handed to playbin on about-to-finish
// for gapless track transitions. Pass "" to clear any staged URI.
func (p *Player) SetNextURI(uri string) {
	var cs *C.char
	if uri != "" {
		if !isAllowedPlayURI(uri) {
			return
		}
		cs = C.CString(uri)
		defer C.free(unsafe.Pointer(cs))
	}
	p.mu.Lock()
	if p.st != nil {
		C.vibez_gst_state_set_next_uri(p.st, cs)
	}
	p.mu.Unlock()
}

// PlayURI loads the given URI (file:// or loopback http://) and starts playback.
func (p *Player) PlayURI(uri string) {
	if !isAllowedPlayURI(uri) {
		return
	}
	cs := C.CString(uri)
	defer C.free(unsafe.Pointer(cs))
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pipeline == nil {
		return
	}
	if p.st != nil {
		C.vibez_gst_state_set_next_uri(p.st, nil)
	}
	p.committedURI = ""
	C.vibez_gst_set_uri(p.pipeline, p.st, cs)
	C.vibez_gst_play(p.pipeline)
	p.wakeBus()
}

// Play resumes a paused pipeline.
func (p *Player) Play() {
	p.mu.Lock()
	if p.pipeline != nil {
		C.vibez_gst_play(p.pipeline)
		p.wakeBus()
	}
	p.mu.Unlock()
}

func (p *Player) wakeBus() {
	select {
	case p.busWake <- struct{}{}:
	default:
	}
}

// Pause pauses the pipeline.
func (p *Player) Pause() {
	p.mu.Lock()
	if p.pipeline != nil {
		C.vibez_gst_pause(p.pipeline)
	}
	p.mu.Unlock()
}

// Stop resets the pipeline to NULL state, releasing network connections.
func (p *Player) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pipeline == nil {
		return
	}
	if p.st != nil {
		C.vibez_gst_state_set_next_uri(p.st, nil)
	}
	p.committedURI = ""
	C.vibez_gst_stop(p.pipeline)
}

// Seek seeks to the given position within the current stream.
func (p *Player) Seek(pos time.Duration) {
	p.mu.Lock()
	if p.pipeline != nil {
		C.vibez_gst_seek(p.pipeline, C.gint64(pos.Nanoseconds()))
	}
	p.mu.Unlock()
}

// SetVolume sets playback volume in [0.0, 1.0].
func (p *Player) SetVolume(v float64) {
	if math.IsNaN(v) {
		v = 0
	}
	v = min(max(v, 0), 1)
	p.mu.Lock()
	if p.pipeline != nil {
		C.vibez_gst_set_volume(p.pipeline, C.gdouble(v))
	}
	p.mu.Unlock()
}

// SetEqualizer sets the 10-band equalizer gains in dB (clamped to [-24, +12]).
// Pass nil or an empty slice to reset all 10 bands to 0 dB.
func (p *Player) SetEqualizer(gains []float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pipeline == nil {
		return
	}
	for i := range 10 {
		gain := 0.0
		if i < len(gains) && !math.IsNaN(gains[i]) && !math.IsInf(gains[i], 0) {
			gain = gains[i]
		}
		C.vibez_gst_set_eq_band(p.eq, p.st, C.gint(i), C.gdouble(gain))
	}
}

// Position returns the current playback position (0 if unknown).
func (p *Player) Position() time.Duration {
	p.mu.Lock()
	if p.pipeline == nil {
		p.mu.Unlock()
		return 0
	}
	ns := int64(C.vibez_gst_position(p.pipeline))
	p.mu.Unlock()
	if ns < 0 {
		return 0
	}
	return time.Duration(ns)
}

// Duration returns total stream duration (0 if unknown or live).
func (p *Player) Duration() time.Duration {
	p.mu.Lock()
	if p.pipeline == nil {
		p.mu.Unlock()
		return 0
	}
	ns := int64(C.vibez_gst_duration(p.pipeline))
	p.mu.Unlock()
	if ns < 0 {
		return 0
	}
	return time.Duration(ns)
}

// Destroy shuts down the bus poller and frees the GStreamer pipeline.
func (p *Player) Destroy() {
	p.destroyOnce.Do(func() {
		close(p.stop)
		p.mu.Lock()
		bus := p.bus
		p.mu.Unlock()
		C.vibez_gst_wake_bus(bus)
		p.wg.Wait()
		p.cbWg.Wait()
		p.mu.Lock()
		if p.bus != nil {
			C.vibez_gst_unref_bus(p.bus)
			p.bus = nil
		}
		if p.pipeline != nil {
			C.vibez_gst_destroy(p.pipeline)
			p.pipeline = nil
		}
		p.eq = nil
		if p.st != nil {
			C.vibez_gst_state_free(p.st)
			p.st = nil
		}
		p.mu.Unlock()
	})
}

func (p *Player) callbackLoop() {
	defer p.cbWg.Done()
	for {
		select {
		case <-p.stop:
			return
		case fn := <-p.cbCh:
			select {
			case <-p.stop:
				return
			default:
			}
			if fn != nil {
				fn()
			}
		}
	}
}

func (p *Player) dispatchCallback(fn func()) {
	if fn == nil {
		return
	}
	select {
	case <-p.stop:
	case p.cbCh <- fn:
	}
}

func (p *Player) busLoop() {
	defer p.wg.Done()
	for {
		select {
		case <-p.stop:
			return
		default:
		}
		t, str := gstWaitBus(p)
		if t == 0 {
			select {
			case <-p.stop:
				return
			case <-p.busWake:
			}
			continue
		}
		if t < 0 {
			continue
		}
		p.handleBusMessage(t, str)
	}
}

func (p *Player) handleBusMessage(msgType int, str string) {
	switch msgType {
	case gstMsgApplication:
		if str != "" {
			p.mu.Lock()
			p.committedURI = str
			p.mu.Unlock()
		}
	case gstMsgStreamStart:
		p.mu.Lock()
		var cb func(string)
		uri := p.committedURI
		if uri != "" {
			p.committedURI = ""
			cb = p.onStreamStart
		}
		p.mu.Unlock()
		if cb != nil {
			p.dispatchCallback(func() { cb(uri) })
		}
	case gstMsgEOS:
		p.mu.Lock()
		cb := p.onEOS
		p.mu.Unlock()
		if cb != nil {
			p.dispatchCallback(cb)
		}
	case gstMsgError:
		msg := provider.Clean(str)
		// gst-libav's AIFF demuxer only handles 16-bit, and playbin picks it
		// only when aiffparse (plugins-bad) is missing. The debug text names
		// the failing element; the pipeline URI may already be the next track.
		if strings.Contains(msg, "avdemux_aiff") && !gstHasElement("aiffparse") {
			msg = fmt.Sprintf("%s (%s)", msg, aiffParserHelp)
		} else if strings.Contains(msg, "No suitable plugins found") || strings.Contains(msg, "missing a plug-in") {
			msg = fmt.Sprintf("%s (%s)", msg, aacDecoderHelp)
		}
		p.mu.Lock()
		cb := p.onError
		p.mu.Unlock()
		if cb != nil {
			p.dispatchCallback(func() { cb(fmt.Errorf("gst: %s", msg)) })
		}
	}
}
