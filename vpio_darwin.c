#include "vpio_darwin.h"

#include <CoreFoundation/CoreFoundation.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

// Implemented in Go (recorder_darwin.go).
extern void goVPIOAudioCallback(uintptr_t handle_id, float *samples, int count);

struct stt_vpio {
    AudioUnit au;
    double sample_rate;
    uintptr_t handle_id;
    atomic_int capturing;
    float *buf;
    UInt32 buf_frames;
};

static int device_has_input_channels(AudioDeviceID dev) {
    AudioObjectPropertyAddress addr = {
        kAudioDevicePropertyStreamConfiguration,
        kAudioDevicePropertyScopeInput,
        kAudioObjectPropertyElementMain
    };
    UInt32 sz = 0;
    if (AudioObjectGetPropertyDataSize(dev, &addr, 0, NULL, &sz) != noErr || sz == 0) {
        return 0;
    }
    AudioBufferList *abl = (AudioBufferList *)malloc(sz);
    if (!abl) {
        return 0;
    }
    int channels = 0;
    if (AudioObjectGetPropertyData(dev, &addr, 0, NULL, &sz, abl) == noErr) {
        for (UInt32 i = 0; i < abl->mNumberBuffers; i++) {
            channels += (int)abl->mBuffers[i].mNumberChannels;
        }
    }
    free(abl);
    return channels > 0;
}

static char *copy_device_name(AudioDeviceID dev) {
    AudioObjectPropertyAddress addr = {
        kAudioObjectPropertyName,
        kAudioObjectPropertyScopeGlobal,
        kAudioObjectPropertyElementMain
    };
    CFStringRef cf_name = NULL;
    UInt32 sz = sizeof(cf_name);
    if (AudioObjectGetPropertyData(dev, &addr, 0, NULL, &sz, &cf_name) != noErr || !cf_name) {
        return NULL;
    }
    CFIndex max_len = CFStringGetMaximumSizeForEncoding(CFStringGetLength(cf_name), kCFStringEncodingUTF8) + 1;
    char *buf = (char *)malloc((size_t)max_len);
    if (!buf) {
        CFRelease(cf_name);
        return NULL;
    }
    if (!CFStringGetCString(cf_name, buf, max_len, kCFStringEncodingUTF8)) {
        free(buf);
        buf = NULL;
    }
    CFRelease(cf_name);
    return buf;
}

AudioDeviceID stt_default_input_device(void) {
    AudioDeviceID dev = kAudioObjectUnknown;
    UInt32 sz = sizeof(dev);
    AudioObjectPropertyAddress addr = {
        kAudioHardwarePropertyDefaultInputDevice,
        kAudioObjectPropertyScopeGlobal,
        kAudioObjectPropertyElementMain
    };
    if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &addr, 0, NULL, &sz, &dev) != noErr) {
        return kAudioObjectUnknown;
    }
    return dev;
}

AudioDeviceID stt_default_output_device(void) {
    AudioDeviceID dev = kAudioObjectUnknown;
    UInt32 sz = sizeof(dev);
    AudioObjectPropertyAddress addr = {
        kAudioHardwarePropertyDefaultOutputDevice,
        kAudioObjectPropertyScopeGlobal,
        kAudioObjectPropertyElementMain
    };
    if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &addr, 0, NULL, &sz, &dev) != noErr) {
        return kAudioObjectUnknown;
    }
    return dev;
}

static int get_all_devices(AudioDeviceID **out_devs) {
    AudioObjectPropertyAddress addr = {
        kAudioHardwarePropertyDevices,
        kAudioObjectPropertyScopeGlobal,
        kAudioObjectPropertyElementMain
    };
    UInt32 sz = 0;
    if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &addr, 0, NULL, &sz) != noErr || sz == 0) {
        *out_devs = NULL;
        return 0;
    }
    AudioDeviceID *devs = (AudioDeviceID *)malloc(sz);
    if (!devs) {
        *out_devs = NULL;
        return 0;
    }
    if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &addr, 0, NULL, &sz, devs) != noErr) {
        free(devs);
        *out_devs = NULL;
        return 0;
    }
    *out_devs = devs;
    return (int)(sz / sizeof(AudioDeviceID));
}

AudioDeviceID stt_find_input_device_by_name(const char *target) {
    if (!target || !target[0]) {
        return kAudioObjectUnknown;
    }
    AudioDeviceID *devs = NULL;
    int n = get_all_devices(&devs);
    AudioDeviceID match = kAudioObjectUnknown;
    for (int i = 0; i < n; i++) {
        if (!device_has_input_channels(devs[i])) {
            continue;
        }
        char *name = copy_device_name(devs[i]);
        if (name) {
            if (strcmp(name, target) == 0) {
                match = devs[i];
                free(name);
                break;
            }
            free(name);
        }
    }
    free(devs);
    return match;
}

int stt_list_input_device_names(char ***out_names) {
    *out_names = NULL;
    AudioDeviceID *devs = NULL;
    int n = get_all_devices(&devs);
    if (n <= 0) {
        return 0;
    }
    char **names = (char **)calloc((size_t)n, sizeof(char *));
    if (!names) {
        free(devs);
        return 0;
    }
    int count = 0;
    for (int i = 0; i < n; i++) {
        if (!device_has_input_channels(devs[i])) {
            continue;
        }
        char *name = copy_device_name(devs[i]);
        if (name) {
            names[count++] = name;
        }
    }
    free(devs);
    *out_names = names;
    return count;
}

void stt_free_device_names(char **names, int count) {
    if (!names) {
        return;
    }
    for (int i = 0; i < count; i++) {
        free(names[i]);
    }
    free(names);
}

static OSStatus vpio_input_cb(void *inRefCon,
                              AudioUnitRenderActionFlags *ioActionFlags,
                              const AudioTimeStamp *inTimeStamp,
                              UInt32 inBusNumber,
                              UInt32 inNumberFrames,
                              AudioBufferList *ioData) {
    (void)inBusNumber;
    (void)ioData;
    stt_vpio_t *v = (stt_vpio_t *)inRefCon;
    if (!v || !atomic_load_explicit(&v->capturing, memory_order_acquire)) {
        return noErr;
    }
    if (inNumberFrames == 0) {
        return noErr;
    }
    if (inNumberFrames > v->buf_frames) {
        float *nb = (float *)realloc(v->buf, (size_t)inNumberFrames * sizeof(float));
        if (!nb) {
            return -108; // memFullErr
        }
        v->buf = nb;
        v->buf_frames = inNumberFrames;
    }

    AudioBufferList abl;
    abl.mNumberBuffers = 1;
    abl.mBuffers[0].mNumberChannels = 1;
    abl.mBuffers[0].mDataByteSize = inNumberFrames * (UInt32)sizeof(float);
    abl.mBuffers[0].mData = v->buf;

    OSStatus err = AudioUnitRender(v->au, ioActionFlags, inTimeStamp, 1, inNumberFrames, &abl);
    if (err != noErr) {
        return err;
    }
    if (atomic_load_explicit(&v->capturing, memory_order_acquire)) {
        goVPIOAudioCallback(v->handle_id, v->buf, (int)inNumberFrames);
    }
    return noErr;
}

static OSStatus vpio_output_silence_cb(void *inRefCon,
                                       AudioUnitRenderActionFlags *ioActionFlags,
                                       const AudioTimeStamp *inTimeStamp,
                                       UInt32 inBusNumber,
                                       UInt32 inNumberFrames,
                                       AudioBufferList *ioData) {
    (void)inRefCon;
    (void)inTimeStamp;
    (void)inBusNumber;
    (void)inNumberFrames;
    if (ioData) {
        for (UInt32 i = 0; i < ioData->mNumberBuffers; i++) {
            if (ioData->mBuffers[i].mData) {
                memset(ioData->mBuffers[i].mData, 0, ioData->mBuffers[i].mDataByteSize);
            }
        }
    }
    *ioActionFlags |= kAudioUnitRenderAction_OutputIsSilence;
    return noErr;
}

stt_vpio_t *stt_vpio_open(AudioDeviceID override_input,
                          AudioDeviceID output_dev,
                          uintptr_t handle_id,
                          double *out_sample_rate,
                          OSStatus *out_err) {
    if (out_err) *out_err = noErr;
    if (out_sample_rate) *out_sample_rate = 0;

    AudioComponentDescription desc;
    memset(&desc, 0, sizeof(desc));
    desc.componentType = kAudioUnitType_Output;
    desc.componentSubType = kAudioUnitSubType_VoiceProcessingIO;
    desc.componentManufacturer = kAudioUnitManufacturer_Apple;

    AudioComponent comp = AudioComponentFindNext(NULL, &desc);
    if (!comp) {
        if (out_err) *out_err = kAudioUnitErr_InvalidProperty;
        return NULL;
    }

    AudioUnit au = NULL;
    OSStatus err = AudioComponentInstanceNew(comp, &au);
    if (err != noErr || !au) {
        if (out_err) *out_err = err;
        return NULL;
    }

    UInt32 one = 1;
    UInt32 zero = 0;
    // Enable both input (bus 1) and output (bus 0) so Apple's VoiceProcessingIO
    // tracks the system playback route as its AEC reference while emitting silence.
    err = AudioUnitSetProperty(au, kAudioOutputUnitProperty_EnableIO,
                               kAudioUnitScope_Input, 1, &one, sizeof(one));
    if (err != noErr) goto fail;

    err = AudioUnitSetProperty(au, kAudioOutputUnitProperty_EnableIO,
                               kAudioUnitScope_Output, 0, &one, sizeof(one));
    if (err != noErr) goto fail;

    if (override_input != kAudioObjectUnknown) {
        err = AudioUnitSetProperty(au, kAudioOutputUnitProperty_CurrentDevice,
                                   kAudioUnitScope_Global, 1, &override_input, sizeof(override_input));
        if (err != noErr) goto fail;
        if (output_dev != kAudioObjectUnknown) {
            err = AudioUnitSetProperty(au, kAudioOutputUnitProperty_CurrentDevice,
                                       kAudioUnitScope_Global, 0, &output_dev, sizeof(output_dev));
            if (err != noErr) goto fail;
        }
    }

    // Query the hardware input sample rate so we never force an unsupported rate
    // (e.g. 48 kHz on MacBook Pro mic vs 16/24 kHz on AirPods HFP).
    AudioStreamBasicDescription hw_fmt;
    memset(&hw_fmt, 0, sizeof(hw_fmt));
    UInt32 sz = sizeof(hw_fmt);
    double rate = 48000.0;
    if (AudioUnitGetProperty(au, kAudioUnitProperty_StreamFormat,
                             kAudioUnitScope_Input, 1, &hw_fmt, &sz) == noErr &&
        hw_fmt.mSampleRate >= 16000.0) {
        rate = hw_fmt.mSampleRate;
    }

    // Activate Apple Voice Processing (AEC + noise suppression + beamforming +
    // macOS Control Center Voice Isolation support) and AGC.
    AudioUnitSetProperty(au, kAUVoiceIOProperty_BypassVoiceProcessing,
                         kAudioUnitScope_Global, 0, &zero, sizeof(zero));
    AudioUnitSetProperty(au, kAUVoiceIOProperty_VoiceProcessingEnableAGC,
                         kAudioUnitScope_Global, 0, &one, sizeof(one));

#if defined(__MAC_14_0)
    // Apply gentle minimum ducking to other apps (YouTube, music) while holding
    // push-to-talk rather than harshly muting playback. Ignore if unsupported on
    // older macOS versions.
    if (__builtin_available(macOS 14.0, *)) {
        AUVoiceIOOtherAudioDuckingConfiguration duck;
        duck.mEnableAdvancedDucking = false;
        duck.mDuckingLevel = kAUVoiceIOOtherAudioDuckingLevelMin;
        AudioUnitSetProperty(au, kAUVoiceIOProperty_OtherAudioDuckingConfiguration,
                             kAudioUnitScope_Global, 0, &duck, sizeof(duck));
    }
#endif

    AudioStreamBasicDescription fmt;
    memset(&fmt, 0, sizeof(fmt));
    fmt.mSampleRate = rate;
    fmt.mFormatID = kAudioFormatLinearPCM;
    fmt.mFormatFlags = kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked;
    fmt.mBytesPerPacket = sizeof(float);
    fmt.mFramesPerPacket = 1;
    fmt.mBytesPerFrame = sizeof(float);
    fmt.mChannelsPerFrame = 1;
    fmt.mBitsPerChannel = 32;

    err = AudioUnitSetProperty(au, kAudioUnitProperty_StreamFormat,
                               kAudioUnitScope_Output, 1, &fmt, sizeof(fmt));
    if (err != noErr) goto fail;

    err = AudioUnitSetProperty(au, kAudioUnitProperty_StreamFormat,
                               kAudioUnitScope_Input, 0, &fmt, sizeof(fmt));
    if (err != noErr) goto fail;

    stt_vpio_t *v = (stt_vpio_t *)calloc(1, sizeof(stt_vpio_t));
    if (!v) {
        err = -108; // memFullErr
        goto fail;
    }
    v->au = au;
    v->sample_rate = rate;
    v->handle_id = handle_id;
    atomic_init(&v->capturing, 0);
    v->buf_frames = 4096;
    v->buf = (float *)malloc((size_t)v->buf_frames * sizeof(float));
    if (!v->buf) {
        free(v);
        err = -108; // memFullErr
        goto fail;
    }

    AURenderCallbackStruct in_cb;
    in_cb.inputProc = vpio_input_cb;
    in_cb.inputProcRefCon = v;
    err = AudioUnitSetProperty(au, kAudioOutputUnitProperty_SetInputCallback,
                               kAudioUnitScope_Global, 0, &in_cb, sizeof(in_cb));
    if (err != noErr) {
        free(v->buf);
        free(v);
        goto fail;
    }

    AURenderCallbackStruct out_cb;
    out_cb.inputProc = vpio_output_silence_cb;
    out_cb.inputProcRefCon = NULL;
    err = AudioUnitSetProperty(au, kAudioUnitProperty_SetRenderCallback,
                               kAudioUnitScope_Input, 0, &out_cb, sizeof(out_cb));
    if (err != noErr) {
        free(v->buf);
        free(v);
        goto fail;
    }

    err = AudioUnitInitialize(au);
    if (err != noErr) {
        free(v->buf);
        free(v);
        goto fail;
    }

    if (out_sample_rate) *out_sample_rate = rate;
    return v;

fail:
    if (out_err) *out_err = err;
    AudioComponentInstanceDispose(au);
    return NULL;
}

OSStatus stt_vpio_start(stt_vpio_t *v) {
    if (!v || !v->au) return kAudioUnitErr_Uninitialized;
    atomic_store_explicit(&v->capturing, 1, memory_order_release);
    OSStatus err = AudioOutputUnitStart(v->au);
    if (err != noErr) {
        atomic_store_explicit(&v->capturing, 0, memory_order_release);
    }
    return err;
}

OSStatus stt_vpio_stop(stt_vpio_t *v) {
    if (!v || !v->au) return noErr;
    atomic_store_explicit(&v->capturing, 0, memory_order_release);
    return AudioOutputUnitStop(v->au);
}

void stt_vpio_close(stt_vpio_t *v) {
    if (!v) return;
    if (v->au) {
        atomic_store_explicit(&v->capturing, 0, memory_order_release);
        AudioOutputUnitStop(v->au);
        AudioUnitUninitialize(v->au);
        AudioComponentInstanceDispose(v->au);
        v->au = NULL;
    }
    free(v->buf);
    v->buf = NULL;
    free(v);
}
