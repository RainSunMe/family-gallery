# syntax=docker/dockerfile:1
# ---------------------------------------------------------------------------
# Face model service for the optional analysis worker (docs/11-ai-analysis.md).
#
# This is the only component that needs an ML runtime. It is deliberately a
# separate image and a separate container from the worker: the worker is plain
# Go and can be replaced in seconds, while this one carries ~800 MB of Python
# and OpenCV and is expected to change rarely.
#
# Model weights are NOT baked in: insightface fetches them once into a volume on
# first start. That keeps the published image free of redistributed weights and
# saves ~200 MB per layer.
#
# Build: docker build -t family-gallery-face:latest ./face
# Run:   docker run --memory 3g family-gallery-face:latest
# ---------------------------------------------------------------------------

# insightface 0.7.3 publishes no wheel for CPython 3.11, so it is compiled from
# source. The toolchain stays in this stage and never reaches the runtime image.
FROM python:3.11-slim AS build
RUN apt-get update \
    && apt-get install -y --no-install-recommends build-essential \
    && rm -rf /var/lib/apt/lists/*
COPY requirements.txt /tmp/requirements.txt
# Cython 3 changed the build so that insightface 0.7.3 no longer compiles, and
# --no-build-isolation is what lets the pinned Cython/numpy be the ones used.
RUN pip install --no-cache-dir "cython<3" "numpy==1.26.4" \
    && pip install --no-cache-dir --no-build-isolation -r /tmp/requirements.txt

FROM python:3.11-slim

# libglib2.0-0 is what opencv-python-headless needs; libgomp1 is OpenMP for
# onnxruntime. Full libGL is not required and would add ~200 MB. util-linux
# provides taskset, which is how the CPU budget is enforced when the container
# runs inside an unprivileged LXC that does not delegate cgroup controllers.
RUN apt-get update \
    && apt-get install -y --no-install-recommends libglib2.0-0 libgomp1 curl util-linux \
    && rm -rf /var/lib/apt/lists/*

COPY --from=build /usr/local/lib/python3.11/site-packages /usr/local/lib/python3.11/site-packages
COPY --from=build /usr/local/bin /usr/local/bin

WORKDIR /app
COPY app.py /app/app.py

# Thread count must match the CPU budget given to the container, otherwise
# onnxruntime spawns one thread per host core and fights the other services.
ENV OMP_NUM_THREADS=4 \
    ORT_NUM_THREADS=4 \
    HOME=/root

EXPOSE 8099
# The first start downloads ~183 MB of weights and loads them; give it room.
HEALTHCHECK --interval=30s --timeout=5s --start-period=180s --retries=3 \
    CMD curl -fsS http://127.0.0.1:8099/healthz || exit 1

CMD ["uvicorn", "app:app", "--host", "0.0.0.0", "--port", "8099", "--workers", "1"]

