#include "i2pd_ffi.h"

#include <algorithm>
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstring>
#include <deque>
#include <exception>
#include <memory>
#include <mutex>
#include <ostream>
#include <streambuf>
#include <string>
#include <vector>

#include "Config.h"
#include "Crypto.h"
#include "Destination.h"
#include "FS.h"
#include "Identity.h"
#include "Log.h"
#include "NetDb.hpp"
#include "RouterContext.h"
#include "Streaming.h"
#include "Transports.h"
#include "Tunnel.h"
#include "TunnelPool.h"
#include "api.h"
#include "util.h"
#include "version.h"

namespace {

char* dup_string(const std::string& s) {
	char* out = static_cast<char*>(std::malloc(s.size() + 1));
	if (out) {
		std::memcpy(out, s.data(), s.size());
		out[s.size()] = '\0';
	}
	return out;
}

void set_err(char** err_out, const std::string& msg) {
	if (err_out) {
		*err_out = dup_string(msg);
	}
}

// Bounded line queue capturing i2pd's std::ostream logs without C->Go callbacks.
class LogRingStreamBuf : public std::streambuf {
public:
	static constexpr size_t kMaxQueuedLines = 512;
	static constexpr size_t kMaxLineLen = 4096;

	void push_line(std::string line) {
		while (!line.empty() && (line.back() == '\r' || line.back() == '\n')) {
			line.pop_back();
		}
		if (line.empty()) {
			return;
		}
		std::lock_guard<std::mutex> lock(mu_);
		if (stopped_) {
			return;
		}
		if (lines_.size() >= kMaxQueuedLines) {
			lines_.pop_front();
		}
		lines_.push_back(std::move(line));
		cv_.notify_one();
	}

	int pop(char* out_buf, size_t out_cap, int timeout_ms) {
		std::unique_lock<std::mutex> lock(mu_);
		auto ready = [&]() { return !lines_.empty() || stopped_; };
		if (timeout_ms < 0) {
			cv_.wait(lock, ready);
		} else if (timeout_ms > 0) {
			cv_.wait_for(lock, std::chrono::milliseconds(timeout_ms), ready);
		}
		if (!lines_.empty()) {
			std::string line = std::move(lines_.front());
			lines_.pop_front();
			size_t n = std::min(line.size(), out_cap > 0 ? out_cap - 1 : 0);
			if (out_buf && out_cap > 0) {
				std::memcpy(out_buf, line.data(), n);
				out_buf[n] = '\0';
			}
			return static_cast<int>(n);
		}
		if (stopped_) {
			return -1;
		}
		return 0;
	}

	void reset() {
		std::lock_guard<std::mutex> lock(mu_);
		lines_.clear();
		partial_.clear();
		stopped_ = false;
	}

	void stop() {
		std::lock_guard<std::mutex> lock(mu_);
		stopped_ = true;
		cv_.notify_all();
	}

protected:
	int_type overflow(int_type ch) override {
		if (ch == traits_type::eof()) {
			return traits_type::not_eof(ch);
		}
		char c = static_cast<char>(ch);
		if (c == '\n') {
			std::string line;
			line.swap(partial_);
			push_line(std::move(line));
		} else if (partial_.size() < kMaxLineLen) {
			partial_.push_back(c);
		}
		return ch;
	}

	std::streamsize xsputn(const char* s, std::streamsize count) override {
		for (std::streamsize i = 0; i < count; ++i) {
			if (s[i] == '\n') {
				std::string line;
				line.swap(partial_);
				push_line(std::move(line));
			} else if (partial_.size() < kMaxLineLen) {
				partial_.push_back(s[i]);
			}
		}
		return count;
	}

private:
	std::mutex mu_;
	std::condition_variable cv_;
	std::deque<std::string> lines_;
	std::string partial_;
	bool stopped_ = false;
};

struct WriteWait {
	std::mutex mu;
	std::condition_variable cv;
	bool done = false;
	bool aborted = false;
	boost::system::error_code ec;
	size_t written = 0;
};

class StreamBridge : public std::enable_shared_from_this<StreamBridge> {
public:
	static constexpr size_t kMaxRecvBuf = 256 * 1024;
	static constexpr size_t kReadChunk = 16 * 1024;
	static constexpr int kReceivePollSeconds = 60;

	explicit StreamBridge(std::shared_ptr<i2p::stream::Stream> stream)
		: stream_(std::move(stream)) {
		if (stream_) {
			auto remote = stream_->GetRemoteIdentity();
			if (remote) {
				remote_b32_ = remote->GetIdentHash().ToBase32();
			}
		}
	}

	void start() {
		std::lock_guard<std::mutex> lock(mu_);
		arm_receive_locked();
	}

	std::string remote_b32() const {
		std::lock_guard<std::mutex> lock(mu_);
		if (!remote_b32_.empty()) {
			return remote_b32_;
		}
		if (stream_) {
			auto remote = stream_->GetRemoteIdentity();
			if (remote) {
				return remote->GetIdentHash().ToBase32();
			}
		}
		return {};
	}

	int read(uint8_t* buf, size_t cap, int timeout_ms, size_t* n_out, char** err_out) {
		if (n_out) {
			*n_out = 0;
		}
		if (!buf || cap == 0) {
			return I2PD_OK;
		}

		std::unique_lock<std::mutex> lock(mu_);
		auto has_event = [&]() {
			return (recv_buf_.size() > recv_off_) || eof_ || closed_;
		};

		if (!has_event()) {
			if (timeout_ms < 0) {
				cv_.wait(lock, has_event);
			} else if (timeout_ms > 0) {
				cv_.wait_for(lock, std::chrono::milliseconds(timeout_ms), has_event);
			}
		}

		size_t avail = recv_buf_.size() - recv_off_;
		if (avail > 0) {
			size_t take = std::min(avail, cap);
			std::memcpy(buf, recv_buf_.data() + recv_off_, take);
			recv_off_ += take;
			if (recv_off_ == recv_buf_.size()) {
				recv_buf_.clear();
				recv_off_ = 0;
			} else if (recv_off_ >= 64 * 1024) {
				recv_buf_.erase(recv_buf_.begin(), recv_buf_.begin() + static_cast<std::ptrdiff_t>(recv_off_));
				recv_off_ = 0;
			}
			if ((recv_buf_.size() - recv_off_) < (kMaxRecvBuf / 2)) {
				arm_receive_locked();
			}
			if (n_out) {
				*n_out = take;
			}
			return I2PD_OK;
		}

		if (closed_) {
			return I2PD_ERR_CLOSED;
		}
		if (eof_) {
			if (!recv_err_.empty()) {
				set_err(err_out, recv_err_);
				return I2PD_ERR_FAILED;
			}
			return I2PD_ERR_EOF;
		}
		return I2PD_ERR_TIMEOUT;
	}

	int write(const uint8_t* buf, size_t len, int timeout_ms, size_t* n_out, char** err_out) {
		if (n_out) {
			*n_out = 0;
		}
		if (!buf || len == 0) {
			return I2PD_OK;
		}

		std::shared_ptr<i2p::stream::Stream> s;
		auto wait = std::make_shared<WriteWait>();
		{
			std::lock_guard<std::mutex> lock(mu_);
			if (closed_ || eof_ || !stream_) {
				return I2PD_ERR_CLOSED;
			}
			auto status = stream_->GetStatus();
			if (status == i2p::stream::eStreamStatusClosed ||
				status == i2p::stream::eStreamStatusReset ||
				status == i2p::stream::eStreamStatusTerminated) {
				eof_ = true;
				return I2PD_ERR_CLOSED;
			}
			s = stream_;
			active_writes_.push_back(wait);
		}

		auto self = shared_from_this();
		s->AsyncSend(buf, len, [self, wait](const boost::system::error_code& ec, size_t bytes_transferred) {
			{
				std::lock_guard<std::mutex> wlock(wait->mu);
				wait->ec = ec;
				wait->written = bytes_transferred;
				wait->done = true;
			}
			wait->cv.notify_all();
			self->remove_write_wait(wait);
		});

		std::unique_lock<std::mutex> wlock(wait->mu);
		auto ready = [&]() { return wait->done || wait->aborted; };
		if (!ready()) {
			if (timeout_ms < 0) {
				wait->cv.wait(wlock, ready);
			} else if (timeout_ms > 0) {
				wait->cv.wait_for(wlock, std::chrono::milliseconds(timeout_ms), ready);
			}
		}

		if (wait->done) {
			if (n_out) {
				*n_out = wait->written;
			}
			if (wait->ec) {
				if (wait->ec == boost::asio::error::operation_aborted) {
					return I2PD_ERR_CLOSED;
				}
				set_err(err_out, wait->ec.message());
				return I2PD_ERR_FAILED;
			}
			return I2PD_OK;
		}
		if (wait->aborted) {
			return I2PD_ERR_CLOSED;
		}
		return I2PD_ERR_TIMEOUT;
	}

	void close() {
		std::shared_ptr<i2p::stream::Stream> s;
		std::vector<std::shared_ptr<WriteWait>> pending_writes;
		{
			std::lock_guard<std::mutex> lock(mu_);
			if (closed_) {
				return;
			}
			closed_ = true;
			s = stream_;
			for (auto& wp : active_writes_) {
				if (auto sp = wp.lock()) {
					pending_writes.push_back(std::move(sp));
				}
			}
			active_writes_.clear();
		}
		cv_.notify_all();
		for (auto& w : pending_writes) {
			{
				std::lock_guard<std::mutex> wlock(w->mu);
				w->aborted = true;
			}
			w->cv.notify_all();
		}
		if (s) {
			s->AsyncClose();
		}
	}

private:
	void remove_write_wait(const std::shared_ptr<WriteWait>& target) {
		std::lock_guard<std::mutex> lock(mu_);
		active_writes_.erase(
			std::remove_if(active_writes_.begin(), active_writes_.end(),
				[&](const std::weak_ptr<WriteWait>& wp) {
					auto sp = wp.lock();
					return !sp || sp == target;
				}),
			active_writes_.end());
	}

	void arm_receive_locked() {
		if (recv_armed_ || eof_ || closed_ || !stream_) {
			return;
		}
		if ((recv_buf_.size() - recv_off_) >= kMaxRecvBuf) {
			return;
		}
		recv_armed_ = true;
		auto tmp = std::make_shared<std::vector<uint8_t>>(kReadChunk);
		auto self = shared_from_this();
		stream_->AsyncReceive(
			boost::asio::buffer(*tmp),
			[self, tmp](const boost::system::error_code& ec, size_t n) {
				std::lock_guard<std::mutex> lock(self->mu_);
				self->recv_armed_ = false;

				if (self->remote_b32_.empty() && self->stream_) {
					auto remote = self->stream_->GetRemoteIdentity();
					if (remote) {
						self->remote_b32_ = remote->GetIdentHash().ToBase32();
					}
				}

				if (n > 0) {
					self->recv_buf_.insert(self->recv_buf_.end(), tmp->begin(), tmp->begin() + static_cast<std::ptrdiff_t>(n));
				}

				if (ec) {
					if (ec == boost::asio::error::timed_out) {
						// Idle poll expired (also triggers SendUpdatedLeaseSet in i2pd); re-arm.
						if (!self->closed_ && !self->eof_) {
							self->arm_receive_locked();
						}
					} else {
						self->eof_ = true;
						if (ec != boost::asio::error::eof &&
							ec != boost::asio::error::operation_aborted &&
							self->recv_err_.empty()) {
							self->recv_err_ = ec.message();
						}
					}
				} else if (!self->closed_ && !self->eof_) {
					self->arm_receive_locked();
				}

				self->cv_.notify_all();
			},
			kReceivePollSeconds);
	}

	std::shared_ptr<i2p::stream::Stream> stream_;
	mutable std::mutex mu_;
	std::condition_variable cv_;
	std::vector<uint8_t> recv_buf_;
	size_t recv_off_ = 0;
	bool recv_armed_ = false;
	bool eof_ = false;
	bool closed_ = false;
	std::string recv_err_;
	std::string remote_b32_;
	std::vector<std::weak_ptr<WriteWait>> active_writes_;
};

struct DialWait {
	std::mutex mu;
	std::condition_variable cv;
	bool done = false;
	bool aborted = false;
	std::shared_ptr<i2p::stream::Stream> stream;
};

struct RouterState {
	static constexpr size_t kMaxAcceptQueue = 64;

	std::mutex lifecycle_mu;
	bool running = false;
	std::shared_ptr<i2p::client::ClientDestination> dest;
	LogRingStreamBuf log_buf;
	std::shared_ptr<std::ostream> log_stream;

	std::mutex accept_mu;
	std::condition_variable accept_cv;
	std::deque<std::shared_ptr<StreamBridge>> accept_queue;
	bool accept_closed = true;

	std::mutex dial_mu;
	std::vector<std::weak_ptr<DialWait>> active_dials;
};

RouterState& state() {
	static RouterState instance;
	return instance;
}

} // namespace

struct i2pd_stream {
	std::shared_ptr<StreamBridge> bridge;
};

extern "C" {

int i2pd_start(const i2pd_config_t* cfg, char** err_out) {
	if (!cfg || !cfg->data_dir || !cfg->private_keys || cfg->private_keys_len == 0) {
		set_err(err_out, "invalid i2pd configuration");
		return I2PD_ERR_INVALID;
	}

	auto& st = state();
	std::lock_guard<std::mutex> lock(st.lifecycle_mu);
	if (st.running) {
		set_err(err_out, "i2pd router is already running in this process");
		return I2PD_ERR_FAILED;
	}

	try {
		i2p::data::PrivateKeys keys;
		size_t parsed = keys.FromBuffer(cfg->private_keys, cfg->private_keys_len);
		if (parsed == 0 || !keys.GetPublic()) {
			set_err(err_out, "failed to parse I2P private keys");
			return I2PD_ERR_INVALID;
		}

		// Build synthetic command-line arguments so libi2pd uses strictly our directories
		// and configured settings, never reading /etc/i2pd or ~/.i2pd.
		// Note: bool_switch() options (notransit, ipv4, ipv6, reservedrange) take no =value;
		// floodfill defaults to false and is also forced off via i2p::context.SetFloodfill(false).
		std::vector<std::string> args;
		args.push_back("bounce-i2p");
		args.push_back(std::string("--datadir=") + cfg->data_dir);
		if (cfg->certs_dir && cfg->certs_dir[0] != '\0') {
			args.push_back(std::string("--certsdir=") + cfg->certs_dir);
		}
		if (cfg->enable_relay != 0) {
			int bw = cfg->relay_bandwidth_kbps > 0 ? cfg->relay_bandwidth_kbps : 128;
			int share = cfg->relay_share_ratio > 0 ? cfg->relay_share_ratio : 80;
			if (share > 100) {
				share = 100;
			}
			uint32_t max_tunnels = cfg->max_transit_tunnels > 0 ? cfg->max_transit_tunnels : 500;
			args.push_back(std::string("--bandwidth=") + std::to_string(bw));
			args.push_back(std::string("--share=") + std::to_string(share));
			args.push_back(std::string("--limits.transittunnels=") + std::to_string(max_tunnels));
		} else {
			args.push_back("--notransit");
			args.push_back("--share=0");
		}
		args.push_back("--reseed.verify=true");
		if (cfg->enable_ipv4) {
			args.push_back("--ipv4");
		}
		if (cfg->enable_ipv6) {
			args.push_back("--ipv6");
		}
		args.push_back("--reservedrange");
		args.push_back(std::string("--loglevel=") + (cfg->log_level && cfg->log_level[0] ? cfg->log_level : "warn"));

		std::vector<char*> argv;
		argv.reserve(args.size());
		for (auto& a : args) {
			argv.push_back(a.data());
		}

		i2p::config::Init();
		i2p::config::ParseCmdline(static_cast<int>(argv.size()), argv.data(), true);
		i2p::config::Finalize();

		i2p::fs::SetAppName("bounce-i2p");
		i2p::fs::DetectDataDir(cfg->data_dir, false);
		i2p::fs::Init();
		if (cfg->certs_dir && cfg->certs_dir[0] != '\0') {
			i2p::fs::SetCertsDir(cfg->certs_dir);
		} else {
			i2p::fs::SetCertsDir("");
		}

		st.log_buf.reset();
		st.log_stream = std::make_shared<std::ostream>(&st.log_buf);
		i2p::log::Logger().SetLogLevel(cfg->log_level && cfg->log_level[0] ? cfg->log_level : "warn");
		i2p::log::Logger().SendTo(st.log_stream);
		i2p::log::Logger().Start();

		i2p::crypto::InitCrypto(false);
		i2p::transport::InitAddressFromIface();
		i2p::context.SetNetID(I2PD_NET_ID);
		i2p::transport::transports.SetCheckReserved(true);
		i2p::context.Init();
		i2p::transport::InitTransports();

		// Explicitly enforce relay / client-only settings: libi2pd/api.cpp does not apply
		// --notransit, --bandwidth, --share, or --limits.transittunnels itself.
		i2p::context.SetFloodfill(false);
		if (cfg->enable_relay != 0) {
			int bw = cfg->relay_bandwidth_kbps > 0 ? cfg->relay_bandwidth_kbps : 128;
			int share = cfg->relay_share_ratio > 0 ? cfg->relay_share_ratio : 80;
			if (share > 100) {
				share = 100;
			}
			uint32_t max_tunnels = cfg->max_transit_tunnels > 0 ? cfg->max_transit_tunnels : 500;
			i2p::context.SetBandwidth(bw);
			i2p::context.SetShareRatio(share);
			i2p::context.SetAcceptsTunnels(true);
			i2p::tunnel::tunnels.SetMaxNumTransitTunnels(max_tunnels);
		} else {
			i2p::context.SetAcceptsTunnels(false);
			i2p::context.SetShareRatio(0);
			i2p::tunnel::tunnels.SetMaxNumTransitTunnels(2);
		}
		i2p::context.SetSupportsV4(cfg->enable_ipv4 != 0);
		i2p::context.SetSupportsV6(cfg->enable_ipv6 != 0);

		i2p::data::netdb.Start();
		i2p::transport::transports.Start();
		i2p::tunnel::tunnels.Start();
		i2p::context.Start();

		// Reset accept queue before creating destination.
		{
			std::lock_guard<std::mutex> alock(st.accept_mu);
			st.accept_queue.clear();
			st.accept_closed = false;
		}

		i2p::util::Mapping params;
		int in_len = cfg->inbound_length > 0 ? cfg->inbound_length : 3;
		int out_len = cfg->outbound_length > 0 ? cfg->outbound_length : 3;
		int in_qty = cfg->inbound_quantity > 0 ? cfg->inbound_quantity : 3;
		int out_qty = cfg->outbound_quantity > 0 ? cfg->outbound_quantity : 3;
		// i2p::util::Mapping stores non-owning std::string_view values, so keep
		// the backing std::strings alive across CreateLocalDestination().
		std::string in_len_str = std::to_string(in_len);
		std::string out_len_str = std::to_string(out_len);
		std::string in_qty_str = std::to_string(in_qty);
		std::string out_qty_str = std::to_string(out_qty);
		params[i2p::client::I2CP_PARAM_INBOUND_TUNNEL_LENGTH] = in_len_str;
		params[i2p::client::I2CP_PARAM_OUTBOUND_TUNNEL_LENGTH] = out_len_str;
		params[i2p::client::I2CP_PARAM_INBOUND_TUNNELS_QUANTITY] = in_qty_str;
		params[i2p::client::I2CP_PARAM_OUTBOUND_TUNNELS_QUANTITY] = out_qty_str;
		params[i2p::client::I2CP_PARAM_LEASESET_TYPE] = "3";
		params[i2p::client::I2CP_PARAM_LEASESET_ENCRYPTION_TYPE] = "4";
		params[i2p::client::I2CP_PARAM_INBOUND_NICKNAME] = "bounce";

		auto dest = i2p::api::CreateLocalDestination(keys, /*isPublic=*/true, &params);
		if (!dest) {
			i2p::api::StopI2P();
			i2p::api::TerminateI2P();
			st.log_buf.stop();
			set_err(err_out, "failed to create I2P local destination");
			return I2PD_ERR_FAILED;
		}

		auto acceptor = [](std::shared_ptr<i2p::stream::Stream> s) {
			if (!s) {
				return;
			}
			auto& st_ref = state();
			auto bridge = std::make_shared<StreamBridge>(std::move(s));
			bool accepted = false;
			{
				std::lock_guard<std::mutex> alock(st_ref.accept_mu);
				if (!st_ref.accept_closed && st_ref.accept_queue.size() < RouterState::kMaxAcceptQueue) {
					st_ref.accept_queue.push_back(bridge);
					accepted = true;
				}
			}
			if (accepted) {
				bridge->start();
				st_ref.accept_cv.notify_one();
			} else {
				bridge->close();
			}
		};

		if (cfg->local_port > 0) {
			auto sd = dest->CreateStreamingDestination(cfg->local_port, /*gzip=*/false);
			if (sd) {
				sd->SetAcceptor(acceptor);
			}
		} else {
			dest->AcceptStreams(acceptor);
		}

		st.dest = std::move(dest);
		st.running = true;
		return I2PD_OK;
	} catch (const std::exception& ex) {
		set_err(err_out, ex.what());
		return I2PD_ERR_FAILED;
	} catch (...) {
		set_err(err_out, "unknown C++ exception starting i2pd");
		return I2PD_ERR_FAILED;
	}
}

void i2pd_stop(void) {
	auto& st = state();
	std::lock_guard<std::mutex> lock(st.lifecycle_mu);
	if (!st.running) {
		return;
	}

	// Wake any blocked Accept() and close queued streams.
	std::deque<std::shared_ptr<StreamBridge>> leftover;
	{
		std::lock_guard<std::mutex> alock(st.accept_mu);
		st.accept_closed = true;
		leftover.swap(st.accept_queue);
	}
	st.accept_cv.notify_all();
	for (auto& b : leftover) {
		b->close();
	}

	// Wake any blocked Dial().
	std::vector<std::shared_ptr<DialWait>> dials;
	{
		std::lock_guard<std::mutex> dlock(st.dial_mu);
		for (auto& wp : st.active_dials) {
			if (auto sp = wp.lock()) {
				dials.push_back(std::move(sp));
			}
		}
		st.active_dials.clear();
	}
	for (auto& d : dials) {
		{
			std::lock_guard<std::mutex> wlock(d->mu);
			d->aborted = true;
		}
		d->cv.notify_all();
	}

	try {
		if (st.dest) {
			st.dest->StopAcceptingStreams();
			i2p::api::DestroyLocalDestination(st.dest);
			st.dest.reset();
		}
		i2p::api::StopI2P();
		i2p::api::TerminateI2P();
	} catch (...) {
		// Best-effort teardown during shutdown.
	}

	st.log_buf.stop();
	st.running = false;
}

void i2pd_set_online(int online) {
	auto& st = state();
	std::lock_guard<std::mutex> lock(st.lifecycle_mu);
	if (!st.running) {
		return;
	}
	i2p::transport::transports.SetOnline(online != 0);
}

void i2pd_get_status(i2pd_status_t* out) {
	if (!out) {
		return;
	}
	std::memset(out, 0, sizeof(*out));
	auto& st = state();
	std::lock_guard<std::mutex> lock(st.lifecycle_mu);
	if (!st.running) {
		return;
	}
	out->router_running = 1;
	out->network_status = static_cast<int>(i2p::context.GetStatus());
	out->known_routers = static_cast<uint32_t>(std::max(0, i2p::data::netdb.GetNumRouters()));
	out->active_peers = static_cast<uint32_t>(i2p::transport::transports.GetNumPeers());
	out->tunnel_creation_success_rate = i2p::tunnel::tunnels.GetTunnelCreationSuccessRate();
	out->total_received_bytes = i2p::transport::transports.GetTotalReceivedBytes();
	out->total_sent_bytes = i2p::transport::transports.GetTotalSentBytes();
	out->in_bandwidth_bps = i2p::transport::transports.GetInBandwidth();
	out->out_bandwidth_bps = i2p::transport::transports.GetOutBandwidth();

	if (st.dest) {
		out->destination_ready = st.dest->IsReady() ? 1 : 0;
		auto pool = st.dest->GetTunnelPool();
		if (pool) {
			out->inbound_tunnels = static_cast<uint32_t>(pool->GetInboundTunnelsList().size());
			out->outbound_tunnels = static_cast<uint32_t>(pool->GetOutboundTunnelsList().size());
		}
	}
}

int i2pd_accept(int timeout_ms, i2pd_stream_t** out_stream, char** err_out) {
	if (!out_stream) {
		return I2PD_ERR_INVALID;
	}
	*out_stream = nullptr;

	auto& st = state();
	std::unique_lock<std::mutex> alock(st.accept_mu);
	auto ready = [&]() { return !st.accept_queue.empty() || st.accept_closed; };
	if (!ready()) {
		if (timeout_ms < 0) {
			st.accept_cv.wait(alock, ready);
		} else if (timeout_ms > 0) {
			st.accept_cv.wait_for(alock, std::chrono::milliseconds(timeout_ms), ready);
		}
	}
	if (!st.accept_queue.empty()) {
		auto bridge = std::move(st.accept_queue.front());
		st.accept_queue.pop_front();
		*out_stream = new i2pd_stream{std::move(bridge)};
		return I2PD_OK;
	}
	if (st.accept_closed) {
		return I2PD_ERR_CLOSED;
	}
	(void)err_out;
	return I2PD_ERR_TIMEOUT;
}

int i2pd_dial(const char* b32_addr, uint16_t remote_port, int timeout_ms, i2pd_stream_t** out_stream, char** err_out) {
	if (!b32_addr || !out_stream) {
		set_err(err_out, "invalid dial arguments");
		return I2PD_ERR_INVALID;
	}
	*out_stream = nullptr;

	std::string_view addr(b32_addr);
	if (addr.size() != 52) {
		set_err(err_out, "invalid b32 address length");
		return I2PD_ERR_INVALID;
	}
	i2p::data::IdentHash ident;
	if (ident.FromBase32(addr) != i2p::data::IdentHash::len) {
		set_err(err_out, "invalid b32 address encoding");
		return I2PD_ERR_INVALID;
	}

	auto& st = state();
	std::shared_ptr<i2p::client::ClientDestination> dest;
	{
		std::lock_guard<std::mutex> lock(st.lifecycle_mu);
		if (!st.running || !st.dest) {
			set_err(err_out, "i2pd router is not running");
			return I2PD_ERR_CLOSED;
		}
		dest = st.dest;
	}

	auto wait = std::make_shared<DialWait>();
	{
		std::lock_guard<std::mutex> dlock(st.dial_mu);
		st.active_dials.push_back(wait);
	}

	dest->CreateStream(
		[wait](std::shared_ptr<i2p::stream::Stream> s) {
			{
				std::lock_guard<std::mutex> wlock(wait->mu);
				wait->stream = std::move(s);
				wait->done = true;
			}
			wait->cv.notify_all();
		},
		ident,
		remote_port);

	std::unique_lock<std::mutex> wlock(wait->mu);
	auto ready = [&]() { return wait->done || wait->aborted; };
	if (!ready()) {
		if (timeout_ms < 0) {
			wait->cv.wait(wlock, ready);
		} else if (timeout_ms > 0) {
			wait->cv.wait_for(wlock, std::chrono::milliseconds(timeout_ms), ready);
		}
	}

	bool done = wait->done;
	bool aborted = wait->aborted;
	auto stream = std::move(wait->stream);
	wlock.unlock();

	{
		std::lock_guard<std::mutex> dlock(st.dial_mu);
		st.active_dials.erase(
			std::remove_if(st.active_dials.begin(), st.active_dials.end(),
				[&](const std::weak_ptr<DialWait>& wp) {
					auto sp = wp.lock();
					return !sp || sp == wait;
				}),
			st.active_dials.end());
	}

	if (aborted) {
		if (stream) {
			stream->AsyncClose();
		}
		return I2PD_ERR_CLOSED;
	}
	if (!done) {
		dest->CancelDestinationRequest(ident, false);
		return I2PD_ERR_TIMEOUT;
	}
	if (!stream) {
		set_err(err_out, "could not resolve remote I2P leaseset or open stream");
		return I2PD_ERR_FAILED;
	}

	// Send initial SYN packet immediately so the remote acceptor wakes up even before first write.
	stream->Send(nullptr, 0);

	auto bridge = std::make_shared<StreamBridge>(std::move(stream));
	bridge->start();
	*out_stream = new i2pd_stream{std::move(bridge)};
	return I2PD_OK;
}

int i2pd_stream_read(i2pd_stream_t* s, uint8_t* buf, size_t cap, int timeout_ms, size_t* n_out, char** err_out) {
	if (!s || !s->bridge) {
		return I2PD_ERR_INVALID;
	}
	return s->bridge->read(buf, cap, timeout_ms, n_out, err_out);
}

int i2pd_stream_write(i2pd_stream_t* s, const uint8_t* buf, size_t len, int timeout_ms, size_t* n_out, char** err_out) {
	if (!s || !s->bridge) {
		return I2PD_ERR_INVALID;
	}
	return s->bridge->write(buf, len, timeout_ms, n_out, err_out);
}

void i2pd_stream_close(i2pd_stream_t* s) {
	if (s && s->bridge) {
		s->bridge->close();
	}
}

void i2pd_stream_free(i2pd_stream_t* s) {
	if (s) {
		if (s->bridge) {
			s->bridge->close();
		}
		delete s;
	}
}

int i2pd_stream_remote_b32(i2pd_stream_t* s, char* out_buf, size_t out_cap) {
	if (!s || !s->bridge || !out_buf || out_cap == 0) {
		return 0;
	}
	std::string b32 = s->bridge->remote_b32();
	size_t n = std::min(b32.size(), out_cap - 1);
	std::memcpy(out_buf, b32.data(), n);
	out_buf[n] = '\0';
	return static_cast<int>(n);
}

int i2pd_pop_log(char* out_buf, size_t out_cap, int timeout_ms) {
	return state().log_buf.pop(out_buf, out_cap, timeout_ms);
}

int i2pd_validate_private_keys(const uint8_t* buf, size_t len, char* b32_out, size_t b32_cap, char** err_out) {
	if (!buf || len == 0) {
		set_err(err_out, "empty private key buffer");
		return I2PD_ERR_INVALID;
	}
	try {
		i2p::data::PrivateKeys keys;
		size_t parsed = keys.FromBuffer(buf, len);
		if (parsed != len || !keys.GetPublic()) {
			set_err(err_out, "PrivateKeys::FromBuffer rejected key material");
			return I2PD_ERR_INVALID;
		}
		std::string b32 = keys.GetPublic()->GetIdentHash().ToBase32();
		if (b32_out && b32_cap > 0) {
			size_t n = std::min(b32.size(), b32_cap - 1);
			std::memcpy(b32_out, b32.data(), n);
			b32_out[n] = '\0';
		}
		return I2PD_OK;
	} catch (const std::exception& ex) {
		set_err(err_out, ex.what());
		return I2PD_ERR_FAILED;
	}
}

const char* i2pd_version(void) {
	return I2PD_VERSION;
}

void i2pd_free_string(char* s) {
	std::free(s);
}

} // extern "C"
