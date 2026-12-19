# syntax=docker/dockerfile:1
# Multi-stage production build for Budget Management on Unraid (zero open host ports via bundled cloudflared).

ARG PYTHON_IMAGE=python:3.12-slim-bookworm
ARG NODE_IMAGE=node:22-bookworm-slim
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.7.12
ARG CLOUDFLARED_IMAGE=cloudflare/cloudflared:latest
ARG DBMATE_IMAGE=ghcr.io/amacneil/dbmate:latest

FROM ${UV_IMAGE} AS uv
FROM ${CLOUDFLARED_IMAGE} AS cloudflared
FROM ${DBMATE_IMAGE} AS dbmate

# Stage 1: Build static SvelteKit 5 PWA
FROM ${NODE_IMAGE} AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi
COPY web/ ./
RUN npm run build

# Stage 2: Install Python dependencies into /opt/venv
FROM ${PYTHON_IMAGE} AS python-deps
COPY --from=uv /uv /usr/local/bin/uv
ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=never UV_PROJECT_ENVIRONMENT=/opt/venv
WORKDIR /src
COPY pyproject.toml uv.lock* ./
RUN uv sync --no-dev --no-install-project
COPY budget/ ./budget/
RUN uv sync --no-dev --no-editable

# Stage 3: Minimal non-root runtime image
FROM ${PYTHON_IMAGE} AS app
ENV PATH=/opt/venv/bin:$PATH PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
RUN groupadd --system --gid 10001 budget \
    && useradd --system --uid 10001 --gid budget --no-create-home --shell /usr/sbin/nologin budget \
    && apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates openssl postgresql-client \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /opt/budget /data/uploads \
    && chown -R budget:budget /opt/budget /data

COPY --from=python-deps /opt/venv /opt/venv
COPY --from=web /src/web/build /opt/budget/web
COPY --from=cloudflared /usr/local/bin/cloudflared /usr/local/bin/cloudflared
COPY --from=dbmate /usr/local/bin/dbmate /usr/local/bin/dbmate
COPY db/migrations /opt/budget/db/migrations
COPY ops /opt/budget/ops
RUN chmod +x /opt/budget/ops/*.sh

USER budget:budget
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["python", "-c", "import urllib.request as u; u.urlopen('http://127.0.0.1:8000/healthz', timeout=4)"]
CMD ["/opt/budget/ops/app-entry.sh"]
