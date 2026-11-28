#include "X23ProUSB.h"

#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOCFPlugIn.h>
#include <IOKit/usb/IOUSBLib.h>
#include <stdbool.h>
#include <stdint.h>
#include <string.h>

enum {
    VendorID = 0x04f3,
    WiredProductID = 0x026e,
    ReceiverProductID = 0x026f,
    StatusReportID = 0x05,
    ConfigurationReportID = 0x06,
    FeatureReportLength = 32,
    RequestTimeoutMilliseconds = 400
};

static bool read_integer(io_service_t service, CFStringRef key, int *value) {
    CFTypeRef property = IORegistryEntryCreateCFProperty(service, key, NULL, 0);
    if (!property) {
        return false;
    }
    bool found = CFGetTypeID(property) == CFNumberGetTypeID() &&
        CFNumberGetValue((CFNumberRef)property, kCFNumberIntType, value);
    CFRelease(property);
    return found;
}

struct ReportFormat {
    uint32_t id;
    uint32_t bits;
    uint32_t count;
};

static bool descriptor_has_configuration_reports(CFDataRef descriptor) {
    const UInt8 *data = CFDataGetBytePtr(descriptor);
    CFIndex length = CFDataGetLength(descriptor);
    struct ReportFormat report = {0};
    struct ReportFormat stack[8];
    size_t depth = 0;
    uint64_t statusBits = 0;
    uint64_t configBits = 0;

    for (CFIndex i = 0; i < length;) {
        UInt8 item = data[i++];
        if (item == 0xfe) {
            if (length - i < 2 || length - i - 2 < data[i]) {
                return false;
            }
            i += data[i] + 2;
            continue;
        }
        unsigned size = item & 3;
        if (size == 3) {
            size = 4;
        }
        if (length - i < size) {
            return false;
        }
        uint32_t value = 0;
        for (unsigned byte = 0; byte < size; ++byte) {
            value |= (uint32_t)data[i++] << (byte * 8);
        }

        switch (item & 0xfc) {
        case 0x74: report.bits = value; break;
        case 0x84: report.id = value; break;
        case 0x94: report.count = value; break;
        case 0xa4:
            if (depth == sizeof(stack) / sizeof(stack[0])) {
                return false;
            }
            stack[depth++] = report;
            break;
        case 0xb4:
            if (depth == 0) {
                return false;
            }
            report = stack[--depth];
            break;
        case 0xb0: {
            uint64_t bits = (uint64_t)report.bits * report.count;
            if (report.id == StatusReportID || report.id == ConfigurationReportID) {
                if (bits > (FeatureReportLength - 1) * 8) {
                    return false;
                }
                if (report.id == StatusReportID) {
                    statusBits += bits;
                } else {
                    configBits += bits;
                }
            }
            break;
        }
        default: break;
        }
    }

    return statusBits == (FeatureReportLength - 1) * 8 && configBits == statusBits;
}

static IOReturn find_transport(io_service_t hidService, io_service_t *usbDevice, UInt16 *interfaceNumber) {
    if (!hidService) {
        return kIOReturnBadArgument;
    }
    CFTypeRef descriptor = IORegistryEntryCreateCFProperty(hidService, CFSTR("ReportDescriptor"), NULL, 0);
    bool supportsReports = descriptor && CFGetTypeID(descriptor) == CFDataGetTypeID() &&
        descriptor_has_configuration_reports((CFDataRef)descriptor);
    if (descriptor) {
        CFRelease(descriptor);
    }
    if (!supportsReports) {
        return kIOReturnUnsupported;
    }

    io_registry_entry_t interface = IO_OBJECT_NULL;
    IOReturn result = IORegistryEntryGetParentEntry(hidService, kIOServicePlane, &interface);
    if (result != kIOReturnSuccess) {
        return result;
    }

    int number = -1;
    if (!IOObjectConformsTo(interface, "IOUSBHostInterface") ||
        !read_integer(interface, CFSTR("bInterfaceNumber"), &number) ||
        number < 0 || number > UINT8_MAX) {
        IOObjectRelease(interface);
        return kIOReturnUnsupported;
    }
    io_registry_entry_t device = IO_OBJECT_NULL;
    result = IORegistryEntryGetParentEntry(interface, kIOServicePlane, &device);
    IOObjectRelease(interface);
    if (result != kIOReturnSuccess) {
        return result;
    }

    int vendor = 0;
    int product = 0;
    if (!IOObjectConformsTo(device, "IOUSBHostDevice") ||
        !read_integer(device, CFSTR("idVendor"), &vendor) ||
        !read_integer(device, CFSTR("idProduct"), &product) ||
        vendor != VendorID || (product != WiredProductID && product != ReceiverProductID)) {
        IOObjectRelease(device);
        return kIOReturnUnsupported;
    }

    *usbDevice = device;
    *interfaceNumber = (UInt16)number;
    return kIOReturnSuccess;
}

static IOReturn transfer(io_service_t hidService, bool reading, UInt8 id, UInt8 *bytes, size_t *length) {
    io_service_t usbDevice = IO_OBJECT_NULL;
    UInt16 interfaceNumber;
    IOReturn result = find_transport(hidService, &usbDevice, &interfaceNumber);
    if (result != kIOReturnSuccess) {
        return result;
    }

    IOCFPlugInInterface **plugin = NULL;
    SInt32 score = 0;
    result = IOCreatePlugInInterfaceForService(
        usbDevice, kIOUSBDeviceUserClientTypeID, kIOCFPlugInInterfaceID, &plugin, &score);
    IOObjectRelease(usbDevice);
    if (result != kIOReturnSuccess) {
        return result;
    }
    if (!plugin) {
        return kIOReturnUnsupported;
    }

    IOUSBDeviceInterface182 **device = NULL;
    HRESULT query = (*plugin)->QueryInterface(
        plugin, CFUUIDGetUUIDBytes(kIOUSBDeviceInterfaceID182), (LPVOID *)&device);
    IODestroyPlugInInterface(plugin);
    if (query != S_OK || !device) {
        return kIOReturnUnsupported;
    }

    // Class requests use the default control pipe while the system HID driver retains its interfaces.
    IOUSBDevRequestTO request = {
        .bmRequestType = reading ? 0xa1 : 0x21,
        .bRequest = reading ? 0x01 : 0x09,
        .wValue = (UInt16)(0x0300 | id),
        .wIndex = interfaceNumber,
        .wLength = FeatureReportLength,
        .pData = bytes,
        .noDataTimeout = RequestTimeoutMilliseconds,
        .completionTimeout = RequestTimeoutMilliseconds
    };
    result = (*device)->DeviceRequestTO(device, &request);
    (*device)->Release(device);
    if (result == kIOReturnSuccess) {
        if (request.wLenDone != FeatureReportLength) {
            return kIOReturnUnderrun;
        }
        *length = request.wLenDone;
    }
    return result;
}

IOReturn X23USBReadFeature(io_service_t hidService, UInt8 id, UInt8 *bytes, size_t *length) {
    if (!bytes || !length || *length < FeatureReportLength ||
        (id != StatusReportID && id != ConfigurationReportID)) {
        return kIOReturnBadArgument;
    }
    return transfer(hidService, true, id, bytes, length);
}

IOReturn X23USBWriteFeature(io_service_t hidService, const UInt8 *bytes, size_t length) {
    if (!bytes || length != FeatureReportLength || bytes[0] != ConfigurationReportID) {
        return kIOReturnBadArgument;
    }
    UInt8 buffer[FeatureReportLength];
    memcpy(buffer, bytes, sizeof(buffer));
    return transfer(hidService, false, buffer[0], buffer, &length);
}
