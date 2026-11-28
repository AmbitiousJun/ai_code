#ifndef X23PRO_USB_H
#define X23PRO_USB_H

#include <IOKit/IOKitLib.h>
#include <stddef.h>

IOReturn X23USBReadFeature(io_service_t hidService, UInt8 id, UInt8 *bytes, size_t *length);
IOReturn X23USBWriteFeature(io_service_t hidService, const UInt8 *bytes, size_t length);

#endif
