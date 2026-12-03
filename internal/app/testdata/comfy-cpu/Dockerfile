# Stock ComfyUI on the CPU, no models: what comfy_real_test.go runs jobs through to check that
# a job leaves nothing behind. The layout matches the curated image (WORKDIR = the ComfyUI root,
# input/ output/ temp/ under it, port 8188), without CUDA and weights.
#
#   docker build -t lendspare-comfy-cpu-test:95dbea1 internal/app/testdata/comfy-cpu
FROM python:3.12-slim

ARG COMFY_COMMIT=95dbea1fc9b78aca8143144779e3a3e1754e9313
ENV PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1

RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /opt/ComfyUI
RUN git init -q . && git remote add origin https://github.com/comfyanonymous/ComfyUI.git \
 && git fetch -q --depth 1 origin "${COMFY_COMMIT}" && git checkout -q FETCH_HEAD && rm -rf .git

RUN pip install torch torchvision torchaudio --index-url https://download.pytorch.org/whl/cpu \
 && pip install -r requirements.txt
RUN python main.py --cpu --quick-test-for-ci

EXPOSE 8188
ENTRYPOINT ["python", "main.py", "--cpu", "--listen", "0.0.0.0", "--port", "8188"]
