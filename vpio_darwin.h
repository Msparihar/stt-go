#ifndef STT_VPIO_DARWIN_H
#define STT_VPIO_DARWIN_H

#include <AudioToolbox/AudioToolbox.h>
#include <CoreAudio/CoreAudio.h>
#include <stdint.h>

typedef struct stt_vpio stt_vpio_t;

AudioDeviceID stt_default_input_device(void);
AudioDeviceID stt_default_output_device(void);
AudioDeviceID stt_find_input_device_by_name(const char *name);

// Returns the number of input devices and populates names (caller frees each
// entry and the array via stt_free_device_names).
int stt_list_input_device_names(char ***out_names);
void stt_free_device_names(char **names, int count);

// Opens and initializes a CoreAudio VoiceProcessingIO unit with hardware AEC,
// noise suppression, AGC, and gentle minimum ducking of other audio.
// If override_input != 0, binds Element 1 to override_input and Element 0 to
// output_dev; otherwise uses the system default input/output pair directly.
stt_vpio_t *stt_vpio_open(AudioDeviceID override_input,
                          AudioDeviceID output_dev,
                          uintptr_t handle_id,
                          double *out_sample_rate,
                          OSStatus *out_err);

OSStatus stt_vpio_start(stt_vpio_t *v);
OSStatus stt_vpio_stop(stt_vpio_t *v);
void stt_vpio_close(stt_vpio_t *v);

#endif
