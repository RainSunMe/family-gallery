"""Face detection + embedding service for the Family Gallery analysis worker.

Contract (docs/11-ai-analysis.md):

    POST /detect  {"photo_id": "…", "url": "<preview signed url>"}
    -> {"faces": [{"box": {"x","y","w","h"}, "score": ..., "embedding": [...]}]}

Deliberate choices:

* **Normalised boxes.** x/y/w/h are fractions of the image, so the main database
  can crop a portrait from a 480px thumbnail or a 1600px preview alike. No face
  pixels are ever stored.
* **L2-normalised embeddings.** Cosine similarity is then a dot product, which
  is what the worker computes against its centroids.
* **Low-confidence faces are dropped here, not upstream.** A side profile or an
  occluded face produces an embedding that is close to everything, and one such
  sample can drag a person's centroid far enough to stop matching them.
* **The image is fetched over HTTP from a short-lived signed URL.** The service
  holds no bucket credentials and never talks to the database.
"""

import os
import urllib.parse
import urllib.request

import cv2
import insightface
import numpy as np
import onnxruntime as ort
from fastapi import FastAPI
from pydantic import BaseModel

# onnxruntime logs one line per session by default, which drowns the container
# log on start-up.
ort.set_default_logger_severity(3)

DET_SIZE = int(os.getenv("FACE_DET_SIZE", "640"))
DET_THRESH = float(os.getenv("FACE_DET_THRESH", "0.5"))
MIN_FACE_RATIO = float(os.getenv("FACE_MIN_RATIO", "0.04"))
MAX_BYTES = int(os.getenv("FACE_MAX_BYTES", str(20 * 1024 * 1024)))

app = FastAPI(title="family-gallery-face")

# buffalo_l: det_10g (16.7 MB) + w600k_r50 (166 MB). Chosen over buffalo_s
# because the household has group photos where small faces matter more than the
# extra ~150 ms per image.
model = insightface.app.FaceAnalysis(
    name=os.getenv("FACE_PACK", "buffalo_l"),
    allowed_modules=["detection", "recognition"],
    providers=["CPUExecutionProvider"],
)
model.prepare(
    ctx_id=-1,
    det_size=(DET_SIZE, DET_SIZE),
    det_thresh=DET_THRESH,
)


class DetectRequest(BaseModel):
    photo_id: str
    url: str


@app.get("/healthz")
def healthz():
    # `models` is populated only after prepare(); a health check that touched a
    # missing entry would report unhealthy on a fresh container for the wrong
    # reason.
    loaded = sorted(name for name, value in getattr(model, "models", {}).items() if value is not None)
    return {"ok": True, "det_size": DET_SIZE, "loaded": loaded}


@app.post("/detect")
def detect(request: DetectRequest):
    image = _decode(_fetch(request.url))
    if image is None:
        return {"faces": []}
    height, width = image.shape[:2]
    faces = []
    for face in model.get(image):
        box_w = float(face.bbox[2] - face.bbox[0]) / width
        box_h = float(face.bbox[3] - face.bbox[1]) / height
        if box_w < MIN_FACE_RATIO or box_h < MIN_FACE_RATIO:
            continue
        embedding = getattr(face, "normed_embedding", None)
        if embedding is None:
            continue
        faces.append({
            "box": {
                "x": float(face.bbox[0]) / width,
                "y": float(face.bbox[1]) / height,
                "w": box_w,
                "h": box_h,
            },
            "score": float(face.det_score),
            "embedding": [float(value) for value in embedding],
        })
    return {"faces": faces}


def _fetch(url: str) -> bytes:
    parsed = urllib.parse.urlparse(url)
    # Only HTTP(S): a signed URL is all this service should ever accept, and a
    # file:// URL would let a caller read the container filesystem.
    if parsed.scheme not in ("http", "https"):
        raise ValueError("unsupported url scheme")
    with urllib.request.urlopen(url, timeout=30) as response:
        payload = response.read(MAX_BYTES + 1)
    if len(payload) > MAX_BYTES:
        raise ValueError("image too large")
    return payload


def _decode(payload: bytes):
    buffer = np.frombuffer(payload, np.uint8)
    return cv2.imdecode(buffer, cv2.IMREAD_COLOR)
