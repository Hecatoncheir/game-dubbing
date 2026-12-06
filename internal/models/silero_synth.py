import sys
import warnings
import wave

import torch

weights, device, budget, speaker, text, output = sys.argv[1:]
torch.set_num_threads(3)
if device == "cuda":
    total = torch.cuda.get_device_properties(0).total_memory
    torch.cuda.set_per_process_memory_fraction(min(1.0, int(budget) / total))

with torch.inference_mode():
    with warnings.catch_warnings():
        warnings.filterwarnings("ignore", message="TypedStorage is deprecated.*",
                                category=UserWarning, module=r"torch\.package\.package_importer")
        model = torch.package.PackageImporter(weights).load_pickle("tts_models", "model")
    model.to(torch.device(device))
    audio = model.apply_tts(text=text, speaker=speaker, sample_rate=48000,
                            put_accent=True, put_yo=True).cpu().flatten()
    if not audio.numel() or not torch.isfinite(audio).all() or audio.abs().max() == 0:
        raise ValueError("Silero вернул пустой или повреждённый звук")
    pcm = (audio.clamp(-1, 1) * 32767).round().short().numpy()
    with wave.open(output, "wb") as wav:
        wav.setparams((1, 2, 48000, 0, "NONE", ""))
        wav.writeframes(pcm.astype("<i2", copy=False).tobytes())
