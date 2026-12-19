# Shared runtime image.
# The default target (runtime) installs Cast from scott/castagent at a pinned
# commit, plus the coding tools in docs/runtime.md.
# It does not use install.sh, which would install anthropic unpinned.
# The stand-in target is only for local tests and CI.
#
#   docker build -t castbot-runtime:s07 .
#   docker build --target standin -t castbot-runtime:s03 .
#
# CASTLET_RUNTIME was checked against cast.runtime at
# 25154fe10b8861cd68331ef385f475cfaa209136:
#   python -m cast.runtime --agent-path PATH --port PORT --host HOST

FROM --platform=$BUILDPLATFORM golang:1.27.5 AS gobuild
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN arch="${TARGETARCH:-$(go env GOARCH)}" \
 && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${arch}" go build -trimpath -ldflags='-s -w' -o /out/castlet ./cmd/castlet \
 && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${arch}" go build -trimpath -ldflags='-s -w' -o /out/cast-standin ./cmd/cast-standin \
 && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${arch}" go build -trimpath -ldflags='-s -w' -o /out/castbot-guest ./cmd/castbot-guest \
 && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${arch}" go build -trimpath -ldflags='-s -w' -o /out/castbot-toolrun ./cmd/castbot-toolrun

FROM python:3.11-slim-bookworm AS cast
ARG CAST_COMMIT=25154fe10b8861cd68331ef385f475cfaa209136
ARG CAST_SHA256=125921ebc311272f2261e37113968b7185d8b1f767343cd03550eebc2df1d0b6
COPY deploy/cast-constraints.txt /tmp/cast-constraints.txt
# The base image already has CA certificates, so this stage does not run apt.
RUN python -c "import hashlib,os,urllib.request; c=os.environ['CAST_COMMIT']; urllib.request.urlretrieve('https://github.com/scott/castagent/archive/'+c+'.tar.gz','/tmp/cast.tar.gz'); h=hashlib.sha256(open('/tmp/cast.tar.gz','rb').read()).hexdigest(); assert h==os.environ['CAST_SHA256'], h" \
 && tar -xzf /tmp/cast.tar.gz -C /tmp \
 && python -m venv /opt/cast \
 && /opt/cast/bin/pip install --no-cache-dir -c /tmp/cast-constraints.txt "/tmp/castagent-${CAST_COMMIT}/python" \
 && cp /tmp/castagent-${CAST_COMMIT}/python/cast/providers/*.json /opt/cast/lib/python3.11/site-packages/cast/providers/ \
 && rm -rf /tmp/cast.tar.gz "/tmp/castagent-${CAST_COMMIT}" /root/.cache \
 && GIT_PYTHON_REFRESH=quiet /opt/cast/bin/python -c "import cast.runtime"

FROM debian:bookworm-slim AS standin
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && sed -i 's/^nobody:x:65534:65534:/nobody:x:65534:998:/' /etc/passwd \
 && printf '%s\n' 'agent:x:999:998::/app/agent:/usr/sbin/nologin' >> /etc/passwd \
 && printf '%s\n' 'castwork:x:998:agent' >> /etc/group \
 && mkdir -p /app/agent \
 && chown nobody:nogroup /app \
 && chown nobody:castwork /app/agent \
 && chmod 2770 /app/agent
COPY --from=gobuild /out/castlet /usr/local/bin/castlet
COPY --from=gobuild /out/cast-standin /usr/local/bin/cast-standin
ENV CASTLET_RUNTIME="/usr/local/bin/cast-standin --addr 127.0.0.1:8081 --agent /app/agent"
EXPOSE 8080
USER nobody
WORKDIR /app
ENTRYPOINT ["/usr/local/bin/castlet"]

FROM python:3.11-slim-bookworm AS runtime
ARG TARGETARCH
COPY deploy/runtime-install.sh /tmp/runtime-install.sh
RUN TARGETARCH="${TARGETARCH}" sh /tmp/runtime-install.sh && rm /tmp/runtime-install.sh \
 && sed -i 's/^nobody:x:65534:65534:/nobody:x:65534:998:/' /etc/passwd \
 && printf '%s\n' 'agent:x:999:998::/app/agent:/usr/sbin/nologin' >> /etc/passwd \
 && printf '%s\n' 'desktop:x:997:997::/app/.desktop:/usr/sbin/nologin' >> /etc/passwd \
 && printf '%s\n' 'castlet:x:996:996::/app:/usr/sbin/nologin' >> /etc/passwd \
 && printf '%s\n' 'desktop:x:997:' >> /etc/group \
 && printf '%s\n' 'castlet:x:996:' >> /etc/group \
 && printf '%s\n' 'castseal:x:995:castlet,nobody' >> /etc/group \
 && printf '%s\n' 'castwork:x:998:agent,desktop,castlet' >> /etc/group \
 && mkdir -p /app/.local/bin /app/.local/share/castbot /app/.local/cache/go-build /app/.local/go/pkg/mod /app/agent /app/.cast /app/.castlet /app/.agent-tmp /app/.desktop \
 && chown -R castlet:castwork /app/agent /app/.local \
 && find /app/agent /app/.local -type d -exec chmod 2770 {} + \
 && chown root:root /app \
 && chmod 755 /app \
 && chown castlet:castseal /app/.cast \
 && chmod 2750 /app/.cast \
 && chown castlet:castlet /app/.castlet \
 && chmod 700 /app/.castlet \
 && chown 999:998 /app/.agent-tmp \
 && chmod 700 /app/.agent-tmp \
 && chown 997:997 /app/.desktop \
 && chmod 700 /app/.desktop
COPY --from=gobuild /out/castlet /usr/local/bin/castlet
COPY --from=gobuild /out/castbot-guest /usr/local/bin/castbot-guest
COPY --from=gobuild /out/castbot-toolrun /usr/local/bin/castbot-toolrun
RUN ln -sf castbot-guest /usr/local/bin/git \
 && ln -sf castbot-guest /usr/local/bin/gh \
 && ln -sf castbot-guest /usr/local/bin/doctl \
 && ln -sf castbot-guest /usr/local/bin/castbot-mcp \
 && ln -sf castbot-guest /usr/local/bin/castbot-desktop \
 && ln -sf castbot-guest /usr/local/bin/castbot-git-credential \
 && chown root:root /usr/local/bin/castbot-toolrun \
 && chmod 0755 /usr/local/bin/castbot-toolrun
COPY --from=cast /opt/cast /opt/cast
COPY deploy/mcp /opt/castbot/mcp
COPY deploy/tooliso /opt/castbot/tooliso
# System directories come before /app/.local/bin so a program installed
# there cannot shadow git, python, or castlet. The runtime process is
# started with the absolute /opt/cast/bin/python path below.
# PYTHONPATH loads the command and file-tool wrapper before Cast.
ENV PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/node/bin:/usr/local/go/bin:/opt/cast/bin:/app/.local/bin"
ENV PYTHONPATH="/opt/castbot/tooliso"
ENV PYTHONDONTWRITEBYTECODE=1
ENV HOME=/app
ENV PYTHONUSERBASE=/app/.local
ENV PIP_DISABLE_PIP_VERSION_CHECK=1
ENV NPM_CONFIG_PREFIX=/app/.local
ENV GOROOT=/usr/local/go
ENV GOPATH=/app/.local/go
ENV GOBIN=/app/.local/bin
ENV GOCACHE=/app/.local/cache/go-build
ENV GOMODCACHE=/app/.local/go/pkg/mod
ENV GOTOOLCHAIN=local
ENV CAST_AGENT_DIR=/app/agent
ENV CASTLET_EGRESS_URL=http://127.0.0.1:8090
# GitPython raises on import when git is absent. The binary is present now.
ENV GIT_PYTHON_REFRESH=quiet
ENV CASTLET_RUNTIME="/opt/cast/bin/python -m cast.runtime --agent-path /app/agent --port 8081 --host 127.0.0.1"
# The runtime and a command share the agent workspace, so git may use a
# repository the runtime prepared there. Other directories stay untouched.
RUN git config --system --add safe.directory /app/agent \
 && git config --system --add safe.directory '/app/agent/*'
EXPOSE 8080
USER root
WORKDIR /app
ENTRYPOINT ["/usr/local/bin/castlet"]
