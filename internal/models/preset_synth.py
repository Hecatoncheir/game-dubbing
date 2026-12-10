import sys
import wave


def mms_synthesize(model_dir, text, wav_file):
    import numpy as np
    import torch
    from transformers import VitsModel, VitsTokenizer

    tokenizer = VitsTokenizer.from_pretrained(model_dir, local_files_only=True)
    model = VitsModel.from_pretrained(model_dir, local_files_only=True, use_safetensors=True)
    inputs = tokenizer(text, return_tensors="pt")
    torch.manual_seed(42)
    with torch.inference_mode():
        samples = model(**inputs).waveform[0].cpu().numpy()
    if not samples.size or not np.isfinite(samples).all() or not np.any(samples):
        raise ValueError("MMS-TTS вернул пустой или повреждённый звук")
    wav_file.setnchannels(1)
    wav_file.setsampwidth(2)
    wav_file.setframerate(model.config.sampling_rate)
    wav_file.writeframes(np.rint(np.clip(samples, -1, 1) * 32767).astype("<i2").tobytes())


def piper_synthesize(model_path, text, wav_file):
    from piper_tts import PiperVoice

    voice = PiperVoice.load(model_path, use_cuda=False)
    voice.synthesize_wav(text, wav_file)
    if not wav_file.getnframes():
        raise ValueError("Piper вернул пустой звук")


def main():
    engine, model_path, text, output = sys.argv[1:]
    with wave.open(output, "wb") as wav_file:
        if engine == "mms-tts-rus":
            mms_synthesize(model_path, text, wav_file)
        else:
            piper_synthesize(model_path, text, wav_file)


if __name__ == "__main__":
    main()
