    const API_BASE = window.__API_BASE__ || window.location.origin;
    function wsBaseUrl() {
      if (window.__WS_BASE__) return window.__WS_BASE__;
      const p = location.protocol === 'https:' ? 'wss:' : 'ws:';
      return p + '//' + location.host;
    }
    function wsHttpBaseUrl() {
      return wsBaseUrl().replace(/^ws(s?):/i, 'http$1:');
    }
    function avatarUrl(a) {
      if (!a) return '';
      if (a.startsWith('http://') || a.startsWith('https://')) return a;
      return API_BASE + '/static/avatars/' + a;
    }
    function fileUrl(u) {
      if (!u) return '';
      if (u.startsWith('http://') || u.startsWith('https://')) return u;
      return API_BASE + '/static/files/' + u;
    }
    function esc(s) { if (!s) return ''; const d = document.createElement('div'); d.textContent = s; return d.innerHTML; }
    function fmtTime(t) {
      if (!t) return '';
      const d = new Date(t), now = new Date(), diff = now - d;
      if (diff < 60000) return '刚刚';
      if (diff < 3600000) return Math.floor(diff / 60000) + '分钟前';
      if (diff < 86400000) return Math.floor(diff / 3600000) + '小时前';
      if (diff < 172800000) return '昨天';
      return (d.getMonth() + 1) + '/' + d.getDate();
    }
    function fmtMsgTime(t) {
      if (!t) return '';
      const d = new Date(t);
      return d.getHours().toString().padStart(2, '0') + ':' + d.getMinutes().toString().padStart(2, '0');
    }

    function genIdempotencyKey() {
      if (typeof crypto !== 'undefined' && crypto.randomUUID) return crypto.randomUUID();
      return 'idemp-' + Date.now() + '-' + Math.random().toString(36).substring(2, 11);
    }

    // Per-runtime tab ID kept strictly in memory so duplicated tabs generate a new ID.
    const TAB_ID = genIdempotencyKey();
    const ACTIVE_TABS_KEY = 'chat_server_active_tabs';
    const TAB_CHANNEL_NAME = 'chat_server_single_session';

    const TokenStore = {
      getAccessToken() {
        try {
          const tok = sessionStorage.getItem('access_token');
          return tok && tok !== 'undefined' ? tok : null;
        } catch {
          return null;
        }
      },
      getRefreshToken() {
        try {
          const rtok = sessionStorage.getItem('refresh_token');
          return rtok && rtok !== 'undefined' ? rtok : null;
        } catch {
          return null;
        }
      },
      setAccessToken(tok) {
        try {
          if (tok && tok !== 'undefined') sessionStorage.setItem('access_token', tok);
        } catch { }
      },
      setTokens(tok, rtok) {
        try {
          if (tok && tok !== 'undefined') sessionStorage.setItem('access_token', tok);
          if (rtok && rtok !== 'undefined') sessionStorage.setItem('refresh_token', rtok);
        } catch { }
      },
      clear() {
        try {
          sessionStorage.removeItem('access_token');
          sessionStorage.removeItem('refresh_token');
        } catch { }
      },
      cleanupLegacyLocalTokens() {
        try {
          localStorage.removeItem('access_token');
          localStorage.removeItem('refresh_token');
        } catch { }
      },
      parseClaims(tok) {
        if (!tok || typeof tok !== 'string') return null;
        const parts = tok.split('.');
        if (parts.length < 2) return null;
        try {
          const b64 = parts[1].replace(/-/g, '+').replace(/_/g, '/');
          const pad = b64.length % 4 ? b64 + '='.repeat(4 - (b64.length % 4)) : b64;
          const bin = atob(pad);
          const bytes = Uint8Array.from(bin, c => c.charCodeAt(0));
          const json = typeof TextDecoder !== 'undefined' ? new TextDecoder().decode(bytes) : decodeURIComponent(escape(bin));
          return JSON.parse(json);
        } catch {
          return null;
        }
      },
      parseTokenId(tok) {
        return this.parseClaims(tok)?.token_id || '';
      },
    };

    const TabSession = {
      channel: null,
      onConflict: null,
      init(onConflict) {
        this.onConflict = onConflict;
        if (typeof BroadcastChannel !== 'undefined' && !this.channel) {
          try {
            this.channel = new BroadcastChannel(TAB_CHANNEL_NAME);
            this.channel.onmessage = (e) => {
              const msg = e?.data;
              if (msg?.type === 'session_claimed' && msg.userId && msg.tabId && msg.tabId !== TAB_ID) {
                this.onConflict?.(msg);
              }
            };
          } catch { }
        }
        if (typeof window !== 'undefined') {
          window.addEventListener('storage', (e) => {
            if (e.key !== ACTIVE_TABS_KEY || !e.newValue) return;
            try {
              const map = JSON.parse(e.newValue);
              if (!map || typeof map !== 'object') return;
              for (const [userId, entry] of Object.entries(map)) {
                if (entry?.tabId && entry.tabId !== TAB_ID) {
                  this.onConflict?.({ type: 'session_claimed', userId, tabId: entry.tabId, tokenId: entry.tokenId || '' });
                }
              }
            } catch { }
          });
        }
      },
      _readMap() {
        try {
          const raw = localStorage.getItem(ACTIVE_TABS_KEY);
          if (!raw) return {};
          const parsed = JSON.parse(raw);
          return parsed && typeof parsed === 'object' ? parsed : {};
        } catch {
          return {};
        }
      },
      _writeMap(map) {
        try {
          localStorage.setItem(ACTIVE_TABS_KEY, JSON.stringify(map));
        } catch { }
      },
      claim(userId, tokenId) {
        if (!userId) return;
        const map = this._readMap();
        map[userId] = { tabId: TAB_ID, tokenId: tokenId || '', ts: Date.now(), nonce: Math.random() };
        this._writeMap(map);
        if (this.channel) {
          try {
            this.channel.postMessage({ type: 'session_claimed', userId, tokenId: tokenId || '', tabId: TAB_ID });
          } catch { }
        }
      },
      isOwner(userId) {
        if (!userId) return true;
        const map = this._readMap();
        const entry = map[userId];
        if (!entry || !entry.tabId) return true;
        return entry.tabId === TAB_ID;
      },
      release(userId) {
        if (!userId) return;
        const map = this._readMap();
        if (map[userId]?.tabId === TAB_ID) {
          delete map[userId];
          this._writeMap(map);
        }
      },
    };

    function calculateRetryDelay(retryCount, baseDelay = 150, maxDelay = 2500) {
      const exponential = Math.min(maxDelay, baseDelay * Math.pow(2, retryCount));
      return Math.floor(Math.random() * exponential);
    }

    class GapHoldingBuffer {
      constructor(initialSeq, onRelease) {
        this.lastContinuousSeq = Number(initialSeq || 0);
        this.pendingQueue = new Map();
        this.onRelease = onRelease;
      }

      getWatermark() {
        return this.lastContinuousSeq;
      }

      setWatermark(seq) {
        const s = Number(seq || 0);
        if (s > this.lastContinuousSeq) {
          this.lastContinuousSeq = s;
          this.drain();
        }
      }

      push(msg) {
        const seq = Number(msg.seq_id || 0);
        if (!seq) {
          this.onRelease(msg);
          return true;
        }
        if (seq <= this.lastContinuousSeq) {
          return false;
        }
        if (seq === this.lastContinuousSeq + 1) {
          this.lastContinuousSeq = seq;
          this.onRelease(msg);
          this.drain();
          return true;
        }

        this.pendingQueue.set(seq, msg);
        return false;
      }

      reconcileDelta(messages) {
        if (!messages || !messages.length) return;
        const sorted = [...messages].sort((a, b) => Number(a.seq_id || 0) - Number(b.seq_id || 0));
        for (const msg of sorted) {
          this.push(msg);
        }
      }

      drain() {
        while (this.pendingQueue.has(this.lastContinuousSeq + 1)) {
          const nextSeq = this.lastContinuousSeq + 1;
          const nextMsg = this.pendingQueue.get(nextSeq);
          this.pendingQueue.delete(nextSeq);
          this.lastContinuousSeq = nextSeq;
          this.onRelease(nextMsg);
        }
      }

      hasGap() {
        return this.pendingQueue.size > 0;
      }
    }

    const api = {

      async req(path, opts = {}, retryCount = 0) {

        let maxRetries = 2;
        let timeoutMs = 8000;
        let allowAutoRetry = true;

        if (path.startsWith('/auth/login') || path.startsWith('/auth/refresh')) {

          maxRetries = 0;
          timeoutMs = 5000;
          allowAutoRetry = false;
        } else if (path.startsWith('/messages/send')) {

          maxRetries = 2;
          timeoutMs = 6000;
        } else if (path.startsWith('/groups') || path.startsWith('/friends/applies')) {

          maxRetries = 2;
          timeoutMs = 8000;
        }

        if (!path.startsWith('/auth/login') && !path.startsWith('/auth/register') && !App.verifyTabOwnership()) {
          throw new Error('您的账号在其他地方登录');
        }

        const headers = { 'Content-Type': 'application/json' };
        const tok = TokenStore.getAccessToken();
        if (tok) headers.Authorization = 'Bearer ' + tok;
        const method = (opts.method || 'GET').toUpperCase();

        headers['grpc-timeout'] = `${timeoutMs}m`;

        if (method !== 'GET' && method !== 'HEAD' && !path.startsWith('/auth/login') && !opts.headers?.['X-Idempotency-Key']) {
          headers['X-Idempotency-Key'] = genIdempotencyKey();
        }
        const fullHeaders = { ...headers, ...opts.headers };

        const controller = new AbortController();
        const timeoutId = setTimeout(() => controller.abort(), timeoutMs);

        try {

          const res = await fetch(API_BASE + path, {
            ...opts,
            headers: fullHeaders,
            signal: controller.signal,
            body: opts.body ? (typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body)) : undefined,
          });
          clearTimeout(timeoutId);

          if (res.status === 401 && !path.startsWith('/auth/')) {
            let errData = null;
            try { errData = await res.json(); } catch (_) {}
            const msg = errData?.message || errData?.msg || '';
            if (msg.includes('其他地方登录') || !TokenStore.getRefreshToken()) {
              App.forceLogout(msg || '登录已过期，请重新登录', 'error');
              throw new Error(msg || '登录已过期，请重新登录');
            }
            await this.refresh(msg);
            const refreshedHeaders = { ...fullHeaders };
            const refreshedTok = TokenStore.getAccessToken();
            if (refreshedTok) refreshedHeaders.Authorization = 'Bearer ' + refreshedTok;
            return this.req(path, { ...opts, headers: refreshedHeaders }, retryCount);
          }

          if (res.status >= 400 && res.status < 500 && res.status !== 429) {
            let errData = null;
            try { errData = await res.json(); } catch (_) {}
            throw new Error(errData?.message || errData?.msg || ('客户端请求错误 HTTP ' + res.status));
          }

          if (res.status === 429) {
            if (allowAutoRetry && retryCount < maxRetries) {
              const retryAfter = parseInt(res.headers.get('Retry-After') || '1', 10);
              const delay = isNaN(retryAfter) ? calculateRetryDelay(retryCount) : retryAfter * 1000;
              await new Promise(r => setTimeout(r, delay));
              return this.req(path, { ...opts, headers: fullHeaders }, retryCount + 1);
            }
            throw new Error('操作过于频繁，请稍候再试');
          }

          if (res.status >= 500) {
            if (allowAutoRetry && retryCount < maxRetries) {
              const delay = calculateRetryDelay(retryCount);
              await new Promise(r => setTimeout(r, delay));
              return this.req(path, { ...opts, headers: fullHeaders }, retryCount + 1);
            }
            let errData = null;
            try { errData = await res.json(); } catch (_) {}
            throw new Error(errData?.message || errData?.msg || ('服务繁忙，请稍后重试 (HTTP ' + res.status + ')'));
          }

          const data = await res.json();

          if (data.code === 1000) return data.data;
          if (data.code === undefined && !data.error && !data.message) return data;

          if (data.code === 1005 && allowAutoRetry && retryCount < maxRetries) {
            const delay = calculateRetryDelay(retryCount);
            await new Promise(r => setTimeout(r, delay));
            return this.req(path, { ...opts, headers: fullHeaders }, retryCount + 1);
          }

          if (data.code === 1006 && !path.startsWith('/auth/')) {
            await this.refresh(data.msg);
            const refreshedHeaders = { ...fullHeaders };
            const refreshedTok = TokenStore.getAccessToken();
            if (refreshedTok) refreshedHeaders.Authorization = 'Bearer ' + refreshedTok;
            return this.req(path, { ...opts, headers: refreshedHeaders }, retryCount);
          }

          throw new Error(data.msg || '业务处理失败');

        } catch (err) {
          clearTimeout(timeoutId);

          const isNetworkError = err instanceof TypeError;
          const isTimeout = err.name === 'AbortError';

          if ((isNetworkError || isTimeout) && allowAutoRetry && retryCount < maxRetries) {
            const delay = calculateRetryDelay(retryCount);
            await new Promise(r => setTimeout(r, delay));
            return this.req(path, { ...opts, headers: fullHeaders }, retryCount + 1);
          }
          if (isTimeout) {
            throw new Error('网络请求超时，请检查连接后重试');
          }
          throw err;
        }
      },
      async refresh(fallbackMsg = '') {
        const rt = TokenStore.getRefreshToken();
        const errMsg = fallbackMsg || '登录已过期，请重新登录';
        if (!rt) { App.forceLogout(errMsg, 'error'); throw new Error(errMsg); }
        try {
          const res = await fetch(API_BASE + '/auth/refresh', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ refresh_token: rt }),
          });
          if (res.ok) {
            const d = await res.json();
            if (d.code === 1000 && d.data?.access_token) {
              TokenStore.setAccessToken(d.data.access_token);
              return d.data.access_token;
            } else if (d.access_token) {
              TokenStore.setAccessToken(d.access_token);
              return d.access_token;
            }
          }
        } catch { }
        App.forceLogout(errMsg, 'error');
        throw new Error(errMsg);
      },
      login(username, password) {
        return this.req('/auth/login', { method: 'POST', body: { username, password } });
      },
      register(username, password) {
        return this.req('/auth/register', { method: 'POST', body: { username, password } });
      },
      logout() { return this.req('/auth/logout', { method: 'POST', body: {} }).catch(() => { }); },
      getUserInfo() { return this.req('/user/info'); },
      updateUserInfo(data) { return this.req('/user/info', { method: 'PUT', body: { uuid: App.me.uuid, ...data } }); },
      uploadAvatar(file) {
        return new Promise(async (resolve, reject) => {
          if (!App.verifyTabOwnership()) {
            reject(new Error('您的账号在其他地方登录'));
            return;
          }
          const fd = new FormData();
          fd.append('avatar', file);
          try {
            const res = await fetch(API_BASE + '/upload/avatar', {
              method: 'POST',
              headers: { Authorization: 'Bearer ' + (TokenStore.getAccessToken() || '') },
              body: fd,
            });
            if (res.status === 401) {
              let errData = null;
              try { errData = await res.json(); } catch (_) {}
              const msg = errData?.message || errData?.msg || '您的账号在其他地方登录';
              App.forceLogout(msg, 'error');
              reject(new Error(msg));
              return;
            }
            const d = await res.json();
            if (d.code === 1000) resolve(d.data);
            else reject(new Error(d.msg || '上传失败'));
          } catch (e) { reject(e); }
        });
      },
      getFriendList() {
        const q = App.me?.uuid ? '?user_id=' + encodeURIComponent(App.me.uuid) : '';
        return this.req('/friends' + q).then(res => {
          const raw = res?.list || res?.friends || (Array.isArray(res) ? res : []);
          return raw.map(f => ({
            friend_id: f.userId || f.user_id || f.friendId || f.friend_id,
            friend_name: f.userName || f.user_name || f.friendName || f.friend_name || f.username || '好友',
            friend_avatar: f.avatar || f.friendAvatar || f.friend_avatar
          }));
        });
      },
      addFriend(friendId) { return this.req('/friends/applies', { method: 'POST', body: { friend_id: friendId } }); },
      deleteFriend(friendId) { return this.req('/friends?friend_id=' + encodeURIComponent(friendId), { method: 'DELETE' }); },
      getGroups() { return this.req('/groups/joined'); },
      createGroup(name) { return this.req('/groups', { method: 'POST', body: { group_name: name } }); },
      getDirectSessions() { return this.req('/sessions/direct'); },
      getGroupSessions() { return this.req('/sessions/group'); },
      openSession(receiveId) { return this.req('/sessions', { method: 'POST', body: { receive_id: receiveId } }); },
      getMessages(targetId, page = 1, pageSize = 20) {
        return this.req('/messages?target_id=' + encodeURIComponent(targetId) + '&page=' + page + '&page_size=' + pageSize);
      },
      syncMessages(targetId, afterSeq = 0, pageSize = 50) {
        return this.req('/messages?target_id=' + encodeURIComponent(targetId) + '&cursor=after_seq:' + afterSeq + '&page_size=' + pageSize);
      },
    };

    const WS_MAX_FRAME_BYTES = 32768;
    const utf8ByteLen = (s) => (typeof TextEncoder !== 'undefined' ? new TextEncoder().encode(s).length : new Blob([s]).size);

    const WS = {
      conn: null, reconnectTimer: null, attempts: 0, maxAttempts: 10, hbTimer: null, kicked: false,
      connect() {
        this.kicked = false;
        if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
        if (this.conn) { this.conn.onclose = null; this.conn.close(); this.conn = null; }
        const uid = App.me?.uuid;
        if (!uid || !App.verifyTabOwnership()) return;
        const tok = TokenStore.getAccessToken();
        if (!tok) return;
        const ws = new WebSocket(wsBaseUrl() + '/ws?token=' + encodeURIComponent(tok));
        ws._hadOpened = false;
        this.conn = ws;
        ws.onopen = () => {
          if (this.conn !== ws) return;
          ws._hadOpened = true;
          this.attempts = 0;
          this.startHB();
          App.setStatus('已连接');
          App.onReconnected();
        };
        ws.onmessage = (e) => {
          if (this.conn !== ws) return;
          try {
            const d = JSON.parse(e.data);
            if (d.type === 'kick') { WS.handleKicked(d.reason || '您的账号在其他地方登录'); return; }
            if (d.action === 'pong') return;
            if (d.type === 'error') {
              if (d.client_msg_id && WS.ackRejectCallbacks?.[d.client_msg_id]) {
                WS.ackRejectCallbacks[d.client_msg_id](new Error(d.message || '消息发送失败'));
                delete WS.ackRejectCallbacks[d.client_msg_id];
                delete WS.ackCallbacks?.[d.client_msg_id];
              }
              return;
            }
            if (d.client_msg_id && WS.ackCallbacks?.[d.client_msg_id]) {
              WS.ackCallbacks[d.client_msg_id]();
              delete WS.ackCallbacks[d.client_msg_id];
              delete WS.ackRejectCallbacks?.[d.client_msg_id];
              if (d.type === 'ack') return;
            }
            if (d.type === 'sync_resp') { App.onSyncResp(d); return; }
            if (d.content || d.send_id) App.onIncoming(d);
          } catch { }
        };
        ws.onclose = (e) => {
          if (this.conn !== ws) return;
          this.stopHB();
          App.setStatus('已断开');
          if (this.kicked) return;
          if (e && e.code === 4001) {
            this.handleKicked(e.reason || '您的账号在其他地方登录');
            return;
          }
          if (!App.verifyTabOwnership()) return;
          if (!ws._hadOpened) {
            this.checkAuthOnHandshakeFailure(ws);
            return;
          }
          if (e && e.code === 1009) {
            const msg = '消息过大（超过 32 KB 上限），连接已被服务端断开，正在自动重连';
            const pendingRejects = Object.values(WS.ackRejectCallbacks || {});
            WS.ackRejectCallbacks = {};
            WS.ackCallbacks = {};
            if (pendingRejects.length > 0) {
              pendingRejects.forEach((rejectFn) => rejectFn(new Error(msg)));
            } else {
              App.showToast(msg, 'error');
            }
          }
          this.reconnect();
        };
        ws.onerror = () => { };
      },
      async checkAuthOnHandshakeFailure(ws) {
        if (this.kicked || this.conn !== ws) return;
        const tok = TokenStore.getAccessToken();
        if (!tok) return;
        try {
          const res = await fetch(API_BASE + '/user/info', {
            headers: { Authorization: 'Bearer ' + tok },
          });
          if (this.kicked || this.conn !== ws) return;
          if (res.status === 401) {
            let errData = null;
            try { errData = await res.json(); } catch (_) {}
            this.handleKicked(errData?.message || errData?.msg || '您的账号在其他地方登录');
            return;
          }
        } catch { }
        if (!this.kicked && this.conn === ws) {
          this.reconnect();
        }
      },
      handleKicked(reason) {
        if (this.kicked) return;
        this.kicked = true;
        this.disconnect();
        App.forceLogout(reason || '您的账号在其他地方登录', 'error');
      },
      sync(targetId, afterSeq = 0, limit = 50) {
        return this.send({
          action: 'sync',
          target_id: targetId,
          after_seq: afterSeq,
          limit: limit,
          timeout_ms: 6000,
        });
      },
      send(d) {
        if (!App.verifyTabOwnership()) return false;
        if (this.conn && this.conn.readyState === WebSocket.OPEN) { this.conn.send(JSON.stringify(d)); return true; }
        return false;
      },
      startHB() { this.stopHB(); this.hbTimer = setInterval(() => { if (this.conn?.readyState === 1) this.conn.send(JSON.stringify({ action: 'ping' })); }, 30000); },
      stopHB() { if (this.hbTimer) { clearInterval(this.hbTimer); this.hbTimer = null; } },
      reconnect() {
        if (this.kicked || !App.verifyTabOwnership()) return;
        if (this.attempts >= this.maxAttempts) { App.setStatus('连接失败'); return; }
        this.attempts++;
        this.reconnectTimer = setTimeout(() => {
          if (!this.kicked && TokenStore.getAccessToken() && App.verifyTabOwnership()) this.connect();
        }, Math.min(1000 * Math.pow(2, this.attempts), 30000));
      },
      disconnect() {
        this.stopHB();
        this.attempts = 0;
        if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
        if (this.conn) {
          this.conn.onclose = null;
          this.conn.close();
          this.conn = null;
        }
      },
    };

    const App = {
      me: null,
      sessionClaimed: false,
      session: null,
      sessions: [],
      friends: [],
      groups: [],
      msgs: [],
      msgPage: 1,
      hasMore: true,
      loadingMsgs: false,

      verifyTabOwnership() {
        if (this.me?.uuid && this.sessionClaimed && !TabSession.isOwner(this.me.uuid)) {
          this.forceLogout('您的账号在其他地方登录', 'error');
          return false;
        }
        return true;
      },

      async init() {
        TokenStore.cleanupLegacyLocalTokens();
        TabSession.init((msg) => {
          if (this.me?.uuid && msg.userId === this.me.uuid && msg.tabId !== TAB_ID) {
            this.forceLogout('您的账号在其他地方登录', 'error');
          }
        });
        if (typeof document !== 'undefined') {
          document.addEventListener('visibilitychange', () => {
            if (document.visibilityState === 'visible') {
              this.onForegroundVisible();
            }
          });
        }
        if (typeof window !== 'undefined') {
          window.addEventListener('pageshow', (e) => {
            if (e.persisted && this.me?.uuid) {
              this.verifyTabOwnership();
            }
          });
          window.addEventListener('pagehide', () => {
            if (this.me?.uuid) {
              TabSession.release(this.me.uuid);
            }
          });
        }
        const tok = TokenStore.getAccessToken();
        if (tok) {
          try { await this.loadMe(); this.showApp(); } catch { TokenStore.clear(); this.showLogin(); }
        } else {
          TokenStore.clear();
          this.showLogin();
        }
      },

      showLogin(clearError = true) {
        document.getElementById('login-page').style.display = 'flex';
        document.getElementById('app-page').style.display = 'none';
        document.getElementById('login-form').classList.remove('hidden');
        document.getElementById('register-form').classList.add('hidden');
        document.getElementById('register-link').classList.add('hidden');
        document.getElementById('auth-subtitle').textContent = '登录以开始聊天';
        if (clearError) {
          const errEl = document.getElementById('login-error');
          if (errEl) {
            errEl.textContent = '';
            errEl.classList.remove('show');
          }
        }
      },

      showRegister() {
        document.getElementById('login-form').classList.add('hidden');
        document.getElementById('register-form').classList.remove('hidden');
        document.getElementById('register-link').classList.remove('hidden');
        document.getElementById('auth-subtitle').textContent = '注册新账号';
        document.getElementById('login-error').classList.remove('show');
      },

      showApp() {
        document.getElementById('login-page').style.display = 'none';
        document.getElementById('app-page').style.display = 'block';
        this.sessionClaimed = true;
        TabSession.claim(this.me?.uuid, TokenStore.parseTokenId(TokenStore.getAccessToken()));
        this.updateSidebar();
        this.loadSessions();
        this.loadFriends();
        this.loadGroups();
        WS.connect();
      },

      async loadMe() {
        const d = await api.getUserInfo();
        this.me = { uuid: d.uuid, nickname: d.nickname, telephone: d.telephone, avatar: d.avatar, email: d.email, signature: d.signature, birthday: d.birthday };
        this.updateSidebar();
      },

      updateSidebar() {
        if (!this.me) return;
        const av = document.getElementById('sidebar-avatar');
        av.innerHTML = this.me.avatar
          ? '<img src="' + avatarUrl(this.me.avatar) + '" alt="">'
          : (this.me.nickname || '?').charAt(0).toUpperCase();
        document.getElementById('sidebar-username').textContent = this.me.nickname || '用户';
      },

      async login() {
        const username = document.getElementById('login-username').value.trim();
        const pwd = document.getElementById('login-password').value;
        const errEl = document.getElementById('login-error');
        const btn = document.getElementById('login-btn');
        const btnText = document.getElementById('login-btn-text');
        const spinner = document.getElementById('login-spinner');
        if (!username || !pwd) { errEl.textContent = '请输入用户名和密码'; errEl.classList.add('show'); return; }
        btn.disabled = true; btnText.classList.add('hidden'); spinner.classList.remove('hidden'); errEl.classList.remove('show');
        try {
          WS.disconnect();
          const d = await api.login(username, pwd);
          const tok = d.accessToken || d.access_token;
          const rtok = d.refreshToken || d.refresh_token;
          TokenStore.setTokens(tok, rtok);
          this.me = { uuid: d.uuid, nickname: d.nickname, telephone: d.telephone, avatar: d.avatar, email: d.email, signature: d.signature, birthday: d.birthday };
          this.showApp();
          this.showToast('登录成功', 'success');
        } catch (e) { errEl.textContent = e.message || '登录失败'; errEl.classList.add('show'); }
        finally { btn.disabled = false; btnText.classList.remove('hidden'); spinner.classList.add('hidden'); }
      },

      async register() {
        const username = document.getElementById('register-username').value.trim();
        const pwd = document.getElementById('register-password').value;
        const confirm = document.getElementById('register-confirm').value;
        const errEl = document.getElementById('login-error');
        const btn = document.getElementById('register-btn');
        const btnText = document.getElementById('register-btn-text');
        const spinner = document.getElementById('register-spinner');
        if (!username || !pwd || !confirm) { errEl.textContent = '请填写所有字段'; errEl.classList.add('show'); return; }
        if (pwd !== confirm) { errEl.textContent = '两次输入的密码不一致'; errEl.classList.add('show'); return; }
        if (username.length < 2 || username.length > 32) { errEl.textContent = '用户名长度为2-32个字符'; errEl.classList.add('show'); return; }
        if (pwd.length < 6 || pwd.length > 32) { errEl.textContent = '密码长度为6-32个字符'; errEl.classList.add('show'); return; }
        btn.disabled = true; btnText.classList.add('hidden'); spinner.classList.remove('hidden'); errEl.classList.remove('show');
        try {
          const d = await api.register(username, pwd);
          const tok = d.accessToken || d.access_token;
          const rtok = d.refreshToken || d.refresh_token;
          if (tok) {
            TokenStore.setTokens(tok, rtok);
            this.me = { uuid: d.uuid, nickname: d.nickname, telephone: d.telephone, avatar: d.avatar, email: d.email, signature: d.signature, birthday: d.birthday };
            this.showApp();
            this.showToast('注册成功', 'success');
          } else {
            this.showLogin();
            document.getElementById('login-username').value = username;
            document.getElementById('register-password').value = '';
            document.getElementById('register-confirm').value = '';
            this.showToast('注册成功，请登录', 'success');
          }
        } catch (e) { errEl.textContent = e.message || '注册失败'; errEl.classList.add('show'); }
        finally { btn.disabled = false; btnText.classList.remove('hidden'); spinner.classList.add('hidden'); }
      },

      clearLocalSession(msg, type) {
        const pendingRejects = Object.values(WS.ackRejectCallbacks || {});
        WS.ackCallbacks = {};
        WS.ackRejectCallbacks = {};
        pendingRejects.forEach((rejectFn) => {
          try { rejectFn(new Error(msg || '会话已结束')); } catch { }
        });
        WS.disconnect();
        const prevUid = this.me?.uuid;
        if (prevUid) {
          TabSession.release(prevUid);
        }
        TokenStore.clear();
        this.sessionClaimed = false;
        this.me = null; this.session = null; this.sessions = []; this.friends = []; this.groups = []; this.msgs = [];
        this.pendingMessages = {}; this.gapBuffers = null;
        this.showLogin(type !== 'error');
        if (type === 'error' && msg) {
          const errEl = document.getElementById('login-error');
          if (errEl) {
            errEl.textContent = msg;
            errEl.classList.add('show');
          }
        }
        this.showToast(msg, type);
      },

      forceLogout(msg = '您的账号在其他地方登录', type = 'error') {
        const hasActiveSession = Boolean(this.me || this.sessionClaimed || TokenStore.getAccessToken());
        if (!hasActiveSession) return;
        this.clearLocalSession(msg, type);
      },

      async logout() {
        const tok = TokenStore.getAccessToken();
        if (tok) {
          try {
            await fetch(wsHttpBaseUrl() + '/ws/logout', {
              method: 'POST',
              headers: { 'Authorization': 'Bearer ' + tok }
            });
          } catch (e) {
            console.warn('WebSocket 登出失败:', e);
          }
        }

        try { await api.logout(); } catch { }

        this.clearLocalSession('已退出登录', 'info');
      },

      showProfile() {
        if (!this.me) return;
        const av = document.getElementById('profile-avatar');
        av.innerHTML = this.me.avatar ? '<img src="' + avatarUrl(this.me.avatar) + '" alt="">' : (this.me.nickname || '?').charAt(0).toUpperCase();
        document.getElementById('profile-name').textContent = this.me.nickname || '未设置昵称';
        document.getElementById('profile-uuid').textContent = 'ID: ' + (this.me.uuid || '');
        document.getElementById('profile-phone').textContent = this.me.telephone || '';
        document.getElementById('profile-nickname-input').value = this.me.nickname || '';
        document.getElementById('profile-email-input').value = this.me.email || '';
        document.getElementById('profile-signature-input').value = this.me.signature || '';
        document.getElementById('profile-birthday-input').value = this.me.birthday || '';
        document.getElementById('profile-modal').classList.remove('hidden');
      },
      closeProfile() { document.getElementById('profile-modal').classList.add('hidden'); },
      async saveProfile() {
        const nickname = document.getElementById('profile-nickname-input').value.trim();
        const email = document.getElementById('profile-email-input').value.trim();
        const signature = document.getElementById('profile-signature-input').value.trim();
        const birthday = document.getElementById('profile-birthday-input').value.trim();
        try {
          const data = {};
          if (nickname) data.nickname = nickname;
          data.email = email; data.signature = signature; data.birthday = birthday;
          await api.updateUserInfo(data);
          this.me.nickname = nickname || this.me.nickname;
          this.me.email = email; this.me.signature = signature; this.me.birthday = birthday;
          this.updateSidebar(); this.closeProfile();
          this.showToast('资料已更新', 'success');
        } catch (e) { this.showToast(e.message || '更新失败', 'error'); }
      },
      async uploadAvatar(input) {
        const file = input.files[0]; if (!file) return;
        try {
          const d = await api.uploadAvatar(file);
          const av = d.avatar || d;
          this.me.avatar = av; this.updateSidebar();
          document.getElementById('profile-avatar').innerHTML = '<img src="' + avatarUrl(av) + '" alt="">';
          this.showToast('头像已更新', 'success');
        } catch (e) { this.showToast(e.message || '上传失败', 'error'); }
        input.value = '';
      },

      switchTab(tab) {
        document.querySelectorAll('.sidebar-tab').forEach(t => t.classList.toggle('active', t.dataset.tab === tab));
        ['sessions', 'friends', 'groups'].forEach(t => {
          document.getElementById('tab-' + t).classList.toggle('hidden', t !== tab);
        });
      },

      async loadSessions() {
        try {
          const [direct, group] = await Promise.all([api.getDirectSessions(), api.getGroupSessions()]);
          this.sessions = [];
          if (direct?.length) direct.forEach(s => this.sessions.push({ sessionId: s.session_id, type: 'direct', targetId: s.user_id, name: s.user_name, avatar: s.avatar, lastMessage: s.last_message, lastTime: s.last_message_time, isPinned: s.is_pinned }));
          if (group?.length) group.forEach(s => this.sessions.push({ sessionId: s.session_id, type: 'group', targetId: s.group_id, name: s.group_name, avatar: s.avatar, lastMessage: s.last_message, lastTime: s.last_message_time, isPinned: s.is_pinned }));
          this.sessions.sort((a, b) => { if (a.isPinned && !b.isPinned) return -1; if (!a.isPinned && b.isPinned) return 1; return new Date(b.lastTime || 0) - new Date(a.lastTime || 0); });
          this.renderSessions();
        } catch (e) { console.error('loadSessions:', e); }
      },
      renderSessions(filter = '') {
        const c = document.getElementById('session-list');
        let list = this.sessions;
        if (filter) { const f = filter.toLowerCase(); list = list.filter(s => s.name.toLowerCase().includes(f)); }
        if (!list.length) { c.innerHTML = '<div class="empty-list">暂无会话</div>'; return; }
        c.innerHTML = list.map(s => {
          const avHtml = s.avatar ? '<img src="' + avatarUrl(s.avatar) + '" alt="">' : esc(s.name).charAt(0).toUpperCase();
          const active = this.session?.sessionId === s.sessionId ? ' active' : '';
          return '<div class="session-item' + active + '" onclick="App.openSession(\'' + esc(s.sessionId) + '\',\'' + s.type + '\',\'' + esc(s.targetId) + '\',\'' + esc(s.name) + '\',\'' + esc(s.avatar || '') + '\')">' +
            '<div class="session-avatar">' + avHtml + '</div>' +
            '<div class="session-info"><div class="session-name truncate">' + esc(s.name) + '</div><div class="session-last-msg truncate">' + esc(s.lastMessage || '暂无消息') + '</div></div>' +
            '<div class="session-meta"><div class="session-time">' + fmtTime(s.lastTime) + '</div></div></div>';
        }).join('');
      },
      filterSessions(v) { this.renderSessions(v); },

      async loadFriends() {
        try { this.friends = await api.getFriendList() || []; this.renderFriends(); } catch (e) { console.error('loadFriends:', e); }
      },
      renderFriends() {
        const c = document.getElementById('friend-list');
        if (!this.friends.length) { c.innerHTML = '<div class="empty-list">暂无好友</div>'; return; }
        c.innerHTML = this.friends.map(f => {
          const avHtml = f.friend_avatar ? '<img src="' + avatarUrl(f.friend_avatar) + '" alt="">' : (f.friend_name || '?').charAt(0).toUpperCase();
          return '<div class="list-item"><div class="list-item-avatar">' + avHtml + '</div>' +
            '<div class="list-item-info"><div class="list-item-name">' + esc(f.remark || f.friend_name) + '</div><div class="list-item-desc">' + esc(f.friend_phone || '') + '</div></div>' +
            '<div class="list-item-actions"><button class="btn btn-primary btn-sm" onclick="App.chatWithFriend(\'' + esc(f.friend_id) + '\',\'' + esc(f.friend_name) + '\',\'' + esc(f.friend_avatar || '') + '\')">聊天</button>' +
            '<button class="btn btn-secondary btn-sm" onclick="App.removeFriend(\'' + esc(f.friend_id) + '\')">删除</button></div></div>';
        }).join('');
      },

      async withButtonLoading(btn, fn, loadingText = '处理中...') {
        const targetBtn = btn || (window.event?.target && window.event.target.tagName === 'BUTTON' ? window.event.target : null);
        if (!targetBtn) {
          return fn();
        }
        if (targetBtn.disabled) return;
        const oldHtml = targetBtn.innerHTML;
        targetBtn.disabled = true;
        targetBtn.classList.add('btn-loading');
        targetBtn.innerHTML = `<span class="btn-spinner"></span>${loadingText}`;
        try {
          await fn();
        } finally {
          targetBtn.disabled = false;
          targetBtn.classList.remove('btn-loading');
          targetBtn.innerHTML = oldHtml;
        }
      },

      async addFriend(btn) {
        const input = document.getElementById('add-friend-input');
        const v = input ? input.value.trim() : '';
        if (!v) { this.showToast('请输入用户ID', 'error'); return; }
        await this.withButtonLoading(btn, async () => {
          try {
            await api.addFriend(v);
            if (input) input.value = '';
            this.showToast('好友申请已发送', 'success');
            this.loadFriends();
          } catch (e) {

            this.showToast(e.message || '申请发送失败，请重试', 'error');
          }
        }, '提交中...');
      },
      async removeFriend(id) {
        if (!confirm('确定删除该好友？')) return;
        try { await api.deleteFriend(id); this.showToast('已删除好友', 'success'); this.loadFriends(); }
        catch (e) { this.showToast(e.message || '删除失败', 'error'); }
      },

      async loadGroups() {
        try { this.groups = await api.getGroups() || []; this.renderGroups(); } catch (e) { console.error('loadGroups:', e); }
      },
      renderGroups() {
        const c = document.getElementById('group-list');
        if (!this.groups.length) { c.innerHTML = '<div class="empty-list">暂无群组</div>'; return; }
        c.innerHTML = this.groups.map(g => {
          const avHtml = g.avatar ? '<img src="' + avatarUrl(g.avatar) + '" alt="">' : (g.groupName || '?').charAt(0).toUpperCase();
          return '<div class="list-item"><div class="list-item-avatar">' + avHtml + '</div>' +
            '<div class="list-item-info"><div class="list-item-name">' + esc(g.groupName) + '</div></div>' +
            '<div class="list-item-actions"><button class="btn btn-primary btn-sm" onclick="App.chatWithGroup(\'' + esc(g.groupId) + '\',\'' + esc(g.groupName) + '\',\'' + esc(g.avatar || '') + '\')">聊天</button></div></div>';
        }).join('');
      },

      async createGroup(btn) {
        const input = document.getElementById('create-group-input');
        const v = input ? input.value.trim() : '';
        if (!v) { this.showToast('请输入群组名称', 'error'); return; }
        await this.withButtonLoading(btn, async () => {
          try {
            await api.createGroup(v);
            if (input) input.value = '';
            this.showToast('群组已创建', 'success');
            this.loadGroups();
            this.loadSessions();
          } catch (e) {

            this.showToast(e.message || '群组创建超时，请点击重试', 'error');
          }
        }, '创建中...');
      },

      async openSession(sessionId, type, targetId, name, avatar) {
        this.session = { sessionId, type, targetId, name, avatar };
        document.getElementById('chat-empty').style.display = 'none';
        const ca = document.getElementById('chat-active');
        ca.classList.remove('hidden'); ca.style.display = 'flex';
        const caEl = document.getElementById('chat-avatar');
        caEl.innerHTML = avatar ? '<img src="' + avatarUrl(avatar) + '" alt="">' : esc(name).charAt(0).toUpperCase();
        document.getElementById('chat-name').textContent = name;
        document.getElementById('chat-status').textContent = type === 'group' ? '群聊' : '在线';
        document.getElementById('chat-area').classList.add('active');
        document.getElementById('sidebar').classList.add('chat-open');
        this.renderSessions();
        this.msgs = []; this.msgPage = 1; this.hasMore = true;
        await this.loadMsgs();
      },
      closeChat() {
        document.getElementById('chat-area').classList.remove('active');
        document.getElementById('sidebar').classList.remove('chat-open');
      },
      async loadMsgs() {
        if (!this.session || this.loadingMsgs || !this.hasMore) return;
        this.loadingMsgs = true;
        const c = document.getElementById('chat-messages');
        try {
          const res = await api.getMessages(this.session.targetId, this.msgPage, 20);
          const data = res?.list || res;
          if (data?.length) {
            const oldH = c.scrollHeight;
            const oldT = c.scrollTop;
            const reversed = [...data].reverse();
            c.insertAdjacentHTML('afterbegin', reversed.map(m => this.renderMsg(m)).join(''));
            c.scrollTop = c.scrollHeight - oldH + oldT;
            this.msgPage++;
            if (data.length < 20) this.hasMore = false;

            for (const m of data) {
              if (!this.msgs.some(existing => (m.seq_id && existing.seq_id === m.seq_id) || (m.client_msg_id && existing.client_msg_id === m.client_msg_id))) {
                this.msgs.push(m);
              }
            }
            let maxSeq = 0;
            for (const m of this.msgs) {
              if (m.seq_id && m.seq_id > maxSeq) maxSeq = m.seq_id;
            }
            const buf = this.getOrCreateGapBuffer(this.session.targetId);
            buf.setWatermark(maxSeq);
          } else { this.hasMore = false; }
        } catch (e) { console.error('loadMsgs:', e); }
        finally { this.loadingMsgs = false; }
      },

      renderMsg(m) {
        const self = m.send_id === this.me.uuid;
        const av = m.send_avatar;
        const sender = m.send_name || (self ? '我' : '对方');
        let content = '';
        switch (m.type) {
          case 1: content = '<div class="message-bubble">' + esc(m.content) + '</div>'; break;
          case 2: content = '<div class="message-bubble"><img class="message-image" src="' + fileUrl(m.url) + '" onclick="App.previewImg(\'' + fileUrl(m.url) + '\')" alt="image"></div>'; break;
          case 3: content = '<div class="message-bubble"><a class="message-file" href="' + fileUrl(m.url) + '" target="_blank" download="' + esc(m.file_name || 'file') + '">&#128206; ' + esc(m.file_name || '文件') + '</a></div>'; break;
          default: content = '<div class="message-bubble">' + esc(m.content || '[未知消息]') + '</div>';
        }
        const avHtml = av ? '<img src="' + avatarUrl(av) + '" alt="">' : sender.charAt(0).toUpperCase();
        const senderHtml = !self && this.session?.type === 'group' ? '<div class="message-sender">' + esc(sender) + '</div>' : '';

        let statusHtml = '';
        if (m.client_msg_id && m.status === 'sending') {
          statusHtml = `<span class="msg-status sending" id="msg-status-${m.client_msg_id}" title="发送中..."></span>`;
        } else if (m.client_msg_id && m.status === 'failed') {
          statusHtml = `<span class="msg-status failed" id="msg-status-${m.client_msg_id}" title="发送失败，点击重试" onclick="App.retryMessage('${m.client_msg_id}')">&#9888;</span>`;
        }

        return '<div class="message ' + (self ? 'sent' : 'received') + '">' +
          '<div class="message-avatar">' + avHtml + '</div>' +
          '<div class="message-content">' + senderHtml + content + '<div class="message-time">' + fmtMsgTime(m.created_at) + statusHtml + '</div></div></div>';
      },

      buildWsMessagePayload(pending) {
        return {
          session_id: pending.sessionId,
          type: pending.type,
          content: pending.content,
          send_id: this.me.uuid,
          send_name: this.me.nickname,
          send_avatar: this.me.avatar,
          receive_id: pending.targetId,
          client_msg_id: pending.client_msg_id,
          timeout_ms: 4000,
        };
      },

      async sendMessage() {
        const input = document.getElementById('chat-input');
        const content = input ? input.value.trim() : '';
        if (!content || !this.session) return;

        const previewBytes = utf8ByteLen(JSON.stringify(this.buildWsMessagePayload({
          sessionId: this.session.sessionId,
          type: 0,
          content,
          targetId: this.session.targetId,
          client_msg_id: '0000000000000-0000000',
        })));
        if (previewBytes > WS_MAX_FRAME_BYTES) {
          this.showToast(`消息过大（约 ${Math.ceil(previewBytes / 1024)} KB，超过 32 KB 上限），请精简或分段发送`, 'error');
          return;
        }

        const client_msg_id = Date.now() + '-' + Math.random().toString(36).substring(2, 9);
        this.pendingMessages = this.pendingMessages || {};
        this.pendingMessages[client_msg_id] = {
          sessionId: this.session.sessionId,
          type: 0,
          content,
          targetId: this.session.targetId,
          client_msg_id,
        };

        const c = document.getElementById('chat-messages');
        c.insertAdjacentHTML('beforeend', this.renderMsg({
          send_id: this.me.uuid,
          send_name: this.me.nickname,
          send_avatar: this.me.avatar,
          type: 0,
          content,
          created_at: new Date().toISOString(),
          client_msg_id,
          status: 'sending',
        }));
        this.scrollBottom();
        if (input) {
          input.value = '';
          this.autoResizeInput(input);
        }

        this.dispatchMessage(client_msg_id);
      },

      async dispatchMessage(client_msg_id) {
        const pending = this.pendingMessages?.[client_msg_id];
        if (!pending) return;

        const statusEl = document.getElementById(`msg-status-${client_msg_id}`);
        if (statusEl) {
          statusEl.className = 'msg-status sending';
          statusEl.title = '发送中...';
          statusEl.innerHTML = '';
          statusEl.onclick = null;
        }

        try {
          const wsPayload = this.buildWsMessagePayload(pending);
          const wsBytes = utf8ByteLen(JSON.stringify(wsPayload));
          if (WS.conn && WS.conn.readyState === WebSocket.OPEN && wsBytes > WS_MAX_FRAME_BYTES) {
            throw new Error(`消息过大（约 ${Math.ceil(wsBytes / 1024)} KB，超过 32 KB 上限），请精简或分段发送`);
          }
          const wsSent = WS.send(wsPayload);

          if (wsSent) {
            await new Promise((resolve, reject) => {
              const timer = setTimeout(() => {
                delete WS.ackCallbacks?.[client_msg_id];
                delete WS.ackRejectCallbacks?.[client_msg_id];
                reject(new Error('WebSocket 确认超时'));
              }, 4000);
              WS.ackCallbacks = WS.ackCallbacks || {};
              WS.ackRejectCallbacks = WS.ackRejectCallbacks || {};
              WS.ackCallbacks[client_msg_id] = () => {
                clearTimeout(timer);
                resolve();
              };
              WS.ackRejectCallbacks[client_msg_id] = (err) => {
                clearTimeout(timer);
                reject(err);
              };
            });
          } else {

            await api.req('/messages/send', {
              method: 'POST',
              body: {
                session_id: pending.sessionId,
                type: pending.type,
                content: pending.content,
                send_id: this.me.uuid,
                send_name: this.me.nickname,
                send_avatar: this.me.avatar,
                receive_id: pending.targetId,
                client_msg_id,
              },
              headers: {
                'X-Idempotency-Key': client_msg_id,
              },
            });
          }

          if (statusEl) statusEl.remove();
          delete this.pendingMessages[client_msg_id];
        } catch (err) {

          const errMsg = err?.message || '消息发送失败';
          if (statusEl) {
            statusEl.className = 'msg-status failed';
            statusEl.title = `${errMsg}，点击重试`;
            statusEl.innerHTML = '&#9888;';
            statusEl.onclick = () => this.retryMessage(client_msg_id);
          }
          this.showToast(err?.message ? errMsg : '消息发送失败，可点击红色感叹号重新发送', 'error');
        }
      },

      retryMessage(client_msg_id) {
        this.dispatchMessage(client_msg_id);
      },

      getOrCreateGapBuffer(targetId) {
        if (!this.gapBuffers) this.gapBuffers = new Map();
        if (!this.gapBuffers.has(targetId)) {
          let maxSeq = 0;
          if (this.msgs && this.msgs.length) {
            for (const m of this.msgs) {
              if (m.seq_id && m.seq_id > maxSeq) {
                maxSeq = m.seq_id;
              }
            }
          }
          const buf = new GapHoldingBuffer(maxSeq, (releasedMsg) => {
            this.appendMessageToUI(releasedMsg);
          });
          this.gapBuffers.set(targetId, buf);
        }
        return this.gapBuffers.get(targetId);
      },

      appendMessageToUI(d) {
        if (d.seq_id && this.msgs.some(m => m.seq_id === d.seq_id)) return;
        if (d.client_msg_id && this.msgs.some(m => m.client_msg_id === d.client_msg_id)) return;

        this.msgs.push(d);

        const isCurrent = this.session && (
          d.session_id === this.session.sessionId ||
          d.receive_id === this.session.targetId ||
          d.send_id === this.session.targetId
        );
        if (isCurrent && document.getElementById('chat-active').style.display !== 'none') {
          document.getElementById('chat-messages').insertAdjacentHTML('beforeend', this.renderMsg(d));
          this.scrollBottom();
        }

        const s = this.sessions.find(s => s.sessionId === d.session_id || s.targetId === d.receive_id || s.targetId === d.send_id);
        if (s) {
          s.lastMessage = d.content || (d.type === 2 ? '[图片]' : d.type === 3 ? '[文件]' : '');
          s.lastTime = d.created_at || new Date().toISOString();
          this.renderSessions();
        } else {
          this.loadSessions();
        }
      },

      async syncSessionDelta(targetId, watermark) {
        if (!targetId) return;
        try {
          const res = await api.syncMessages(targetId, watermark, 50);
          const list = res?.list || res || [];
          if (list && list.length > 0) {
            const buf = this.getOrCreateGapBuffer(targetId);
            buf.reconcileDelta(list);
          }
        } catch (e) {
          console.warn('[SyncDelta] error reconciling delta via HTTP, trying WS sync:', e);
          WS.sync(targetId, watermark, 50);
        }
      },

      onSyncResp(d) {
        if (!d || !d.target_id) return;
        const list = d.messages || [];
        if (list.length > 0) {
          const buf = this.getOrCreateGapBuffer(d.target_id);
          buf.reconcileDelta(list);
        }
      },

      onReconnected() {
        if (this.session?.targetId) {
          const buf = this.getOrCreateGapBuffer(this.session.targetId);
          this.syncSessionDelta(this.session.targetId, buf.getWatermark());
        }
        this.loadSessions();
      },

      onForegroundVisible() {
        if (!this.me?.uuid || !this.verifyTabOwnership()) return;
        if (this.session?.targetId) {
          const buf = this.getOrCreateGapBuffer(this.session.targetId);
          this.syncSessionDelta(this.session.targetId, buf.getWatermark());
        }
        this.loadSessions();
      },

      onIncoming(d) {
        if (d.client_msg_id) {
          const statusEl = document.getElementById(`msg-status-${d.client_msg_id}`);
          if (statusEl) statusEl.remove();
          if (this.pendingMessages?.[d.client_msg_id]) {
            delete this.pendingMessages[d.client_msg_id];
          }
        }

        if (d.send_id === this.me?.uuid && d.client_msg_id) {
          const existing = this.msgs.find(m => m.client_msg_id === d.client_msg_id);
          if (existing && d.seq_id) {
            existing.seq_id = d.seq_id;
            const targetId = this.session?.targetId || d.receive_id;
            if (targetId) {
              const buf = this.getOrCreateGapBuffer(targetId);
              buf.setWatermark(d.seq_id);
            }
          }
          return;
        }

        const targetId = (d.receive_id && d.receive_id[0] === 'G') ? d.receive_id : (d.send_id === this.me?.uuid ? d.receive_id : d.send_id);
        if (!targetId) {
          this.appendMessageToUI(d);
          return;
        }

        const buf = this.getOrCreateGapBuffer(targetId);
        const ok = buf.push(d);

        if (!ok && buf.hasGap()) {
          this.syncSessionDelta(targetId, buf.getWatermark());
        }
      },
      handleInputKeydown(e) { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); this.sendMessage(); } },
      autoResizeInput(ta) { ta.style.height = 'auto'; ta.style.height = Math.min(ta.scrollHeight, 120) + 'px'; },
      scrollBottom() { const c = document.getElementById('chat-messages'); requestAnimationFrame(() => { c.scrollTop = c.scrollHeight; }); },

      async chatWithFriend(fid, name, av) {
        try {
          try { await api.openSession(fid); } catch (_) {}
          const sid = 'P_' + (this.me?.uuid < fid ? this.me.uuid + '_' + fid : fid + '_' + this.me?.uuid);
          this.openSession(sid, 'direct', fid, name, av);
        } catch (e) { this.showToast('无法打开会话: ' + e.message, 'error'); }
      },
      async chatWithGroup(gid, name, av) {
        try {
          await api.openSession(gid);
          await this.loadSessions();
          const s = this.sessions.find(s => s.targetId === gid);
          if (s) this.openSession(s.sessionId, s.type, s.targetId, s.name, s.avatar);
        } catch (e) { this.showToast('无法打开会话: ' + e.message, 'error'); }
      },

      setStatus(s) {
        const el = document.getElementById('chat-status');
        if (el && this.session?.type === 'direct') el.textContent = s;
      },

      previewImg(url) {
        const o = document.createElement('div');
        o.className = 'image-preview-overlay';
        o.innerHTML = '<img src="' + url + '" alt="preview">';
        o.onclick = () => o.remove();
        document.body.appendChild(o);
      },

      showToast(msg, type = 'info') {
        const c = document.getElementById('toast-container');
        const t = document.createElement('div');
        t.className = 'toast ' + type;
        const icons = { success: '&#10003;', error: '&#10007;', info: '&#8505;' };
        t.innerHTML = '<span>' + (icons[type] || '') + '</span><span>' + esc(msg) + '</span>';
        c.appendChild(t);
        setTimeout(() => { t.style.opacity = '0'; t.style.transform = 'translateX(20px)'; t.style.transition = 'all .3s'; setTimeout(() => t.remove(), 300); }, 3000);
      },
    };

    document.getElementById('login-form').addEventListener('submit', e => { e.preventDefault(); App.login(); });
    document.getElementById('register-form').addEventListener('submit', e => { e.preventDefault(); App.register(); });
    document.getElementById('chat-messages').addEventListener('scroll', function () {
      if (this.scrollTop < 50 && App.hasMore && !App.loadingMsgs) App.loadMsgs();
    });
    document.addEventListener('keydown', e => { if (e.key === 'Escape') App.closeProfile(); });

    App.init();
