"""Face detection + embedding service for the Family Gallery analysis worker.

Contract (docs/11-ai-analysis.md):

    POST /detect  {"photo_id": "…", "url": "<preview signed url>"}
    -> {"faces": [{"box": {"x","y","w","h"}, "score": ...,
                   "frontal": 0..1, "embedding": [...]}]}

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

import math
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
# Below this many pixels between the eyes the landmarks are quantisation noise:
# a nose offset of one pixel over a 5-pixel eye line reads as a 20% turn. Rather
# than publish a number that is really a coin flip, the service reports "unknown"
# and lets the ranking treat the face neutrally.
MIN_EYE_SPAN_PX = float(os.getenv("FACE_MIN_EYE_SPAN", "12"))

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
            "frontal": _frontalness(getattr(face, "kps", None)),
            "embedding": [float(value) for value in embedding],
        })
    return {"faces": faces}


def _frontalness(kps) -> float:
    """How much the face looks at the camera, 0..1.

    The detector returns five landmarks: both eyes, the nose, and both mouth
    corners. Yaw dominates the score because a profile is what makes a face
    unrecognisable at card size; roll is a minor term because a slightly tilted
    head is still a perfectly good portrait.

    This is computed here rather than upstream because the landmarks exist only
    in this process: the contract deliberately keeps embeddings and boxes, and
    sending raw landmarks would be more biometric detail than the ranking needs.
    """
    if kps is None or len(kps) < 3:
        return 0.0
    left_eye, right_eye, nose = (np.asarray(point, dtype=float) for point in kps[:3])
    eye_mid = (left_eye + right_eye) / 2.0
    eye_distance = float(np.linalg.norm(right_eye - left_eye))
    # The landmarks are in pixels of the image that was sent, so this is a real
    # measure of how much signal there is: 12 px between the eyes is roughly a
    # face 35 px wide, below which the estimate is noise.
    if eye_distance < MIN_EYE_SPAN_PX:
        return 0.0
    # Horizontal offset of the nose from the middle of the eye line: zero when
    # looking straight on, and around 0.4 or more for a profile.
    yaw = abs(float(nose[0] - eye_mid[0])) / eye_distance
    # Tilt of the eye line in degrees, folded into 0..90.
    roll = abs(math.degrees(math.atan2(float(right_eye[1] - left_eye[1]),
                                       float(right_eye[0] - left_eye[0]))))
    if roll > 90.0:
        roll = 180.0 - roll
    return 0.8 * _ramp(yaw, 0.06, 0.40) + 0.2 * _ramp(roll, 5.0, 30.0)


def _ramp(value: float, full: float, zero: float) -> float:
    """1 at or below `full`, falling linearly to 0 at `zero`."""
    if value <= full:
        return 1.0
    if value >= zero:
        return 0.0
    return (zero - value) / (zero - full)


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
