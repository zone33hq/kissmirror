# The pypi workload of the demo (demo spec §6): the requirements installed
# with pip, then, in the full run, again with uv into a second environment.
# Neither client has a cache of its own (--no-cache-dir, UV_NO_CACHE), so the
# second install asks KissMirror for every file the first one fetched: that
# is two clients sharing one cache, and it shows as hits in Act 1 already.
#
# The index comes in as build arguments, never ENV, as the guides publish it
# (PIP_INDEX_URL, UV_DEFAULT_INDEX): an image built this way does not carry
# the mirror's address into production.

# python:3.13-slim, the base of every workload.
FROM python:3.13-slim@sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0 AS base
ENV PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_NO_CACHE_DIR=1 PIP_PROGRESS_BAR=off

ARG INDEX
ARG MIRROR_HOST
ARG REQUIREMENTS
ARG IMPORTS
ARG WITH_UV
COPY requirements.txt requirements-quick.txt /tmp/
RUN python3 -m venv /opt/pip \
 && /opt/pip/bin/pip install --index-url "$INDEX" --trusted-host "${MIRROR_HOST%%:*}" \
      -r "/tmp/$REQUIREMENTS" \
 && /opt/pip/bin/python -c "import $IMPORTS"
# uv 0.12.19 from ghcr.io, through the mirror like everything else. It is
# copied in the quick run too, where it costs nothing: the oci workload pulls
# the same digest in the same act, and BuildKit fetches a digest once. Only
# the full run installs with it; the quick one keeps to the smallest thing
# that proves the row.
COPY --from=ghcr.io/astral-sh/uv:0.12.19@sha256:04d046b13e60d6bcec73cbc5e1cad25d680dea90c8573340950a0ac2d1aef424 /uv /usr/local/bin/uv
RUN if [ -n "$WITH_UV" ]; then \
      UV_NO_CACHE=1 UV_DEFAULT_INDEX="$INDEX" UV_INSECURE_HOST="${MIRROR_HOST%%:*}" \
        uv venv /opt/uv \
 &&   UV_NO_CACHE=1 UV_DEFAULT_INDEX="$INDEX" UV_INSECURE_HOST="${MIRROR_HOST%%:*}" \
        uv pip install --python /opt/uv/bin/python -r "/tmp/$REQUIREMENTS" \
 &&   /opt/uv/bin/python -c "import $IMPORTS"; \
    fi
