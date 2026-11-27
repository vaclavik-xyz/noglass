//go:build darwin && cgo

#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>
#import <objc/runtime.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

// Minimal declarations for Apple's private CoreGraphics CGVirtualDisplay API.
// Resolved dynamically via NSClassFromString so linking never fails across macOS versions.
@interface NGVirtualDisplayMode : NSObject
- (instancetype)initWithWidth:(NSUInteger)width height:(NSUInteger)height refreshRate:(CGFloat)refreshRate;
@end

@interface NGVirtualDisplaySettings : NSObject
@property (nonatomic) NSUInteger hiDPI;
@property (nonatomic, copy) NSArray *modes;
@end

@interface NGVirtualDisplayDescriptor : NSObject
@property (nonatomic, copy) NSString *name;
@property (nonatomic) NSUInteger maxPixelsWide;
@property (nonatomic) NSUInteger maxPixelsHigh;
@property (nonatomic) CGSize sizeInMillimeters;
@property (nonatomic) uint32_t vendorID;
@property (nonatomic) uint32_t productID;
@property (nonatomic) uint32_t serialNum;
@property (nonatomic, strong) dispatch_queue_t queue;
@property (nonatomic, copy) void (^terminationHandler)(id, id);
@end

@interface NGVirtualDisplay : NSObject
@property (nonatomic, readonly) CGDirectDisplayID displayID;
- (instancetype)initWithDescriptor:(id)descriptor;
- (BOOL)applySettings:(id)settings;
@end

int ng_vdisplay_available(void) {
    @autoreleasepool {
        return (NSClassFromString(@"CGVirtualDisplay") != nil &&
                NSClassFromString(@"CGVirtualDisplayDescriptor") != nil &&
                NSClassFromString(@"CGVirtualDisplayMode") != nil &&
                NSClassFromString(@"CGVirtualDisplaySettings") != nil) ? 1 : 0;
    }
}

int ng_vdisplay_is_online(uint32_t displayID) {
    if (displayID == 0) {
        return 0;
    }
    return CGDisplayIsOnline((CGDirectDisplayID)displayID) ? 1 : 0;
}

void* ng_vdisplay_create(uint32_t width, uint32_t height, uint32_t refresh, int hidpi,
                         const char* name, uint32_t* outDisplayID,
                         char* errBuf, size_t errBufLen) {
    @autoreleasepool {
        Class descCls = NSClassFromString(@"CGVirtualDisplayDescriptor");
        Class modeCls = NSClassFromString(@"CGVirtualDisplayMode");
        Class settingsCls = NSClassFromString(@"CGVirtualDisplaySettings");
        Class displayCls = NSClassFromString(@"CGVirtualDisplay");

        if (!descCls || !modeCls || !settingsCls || !displayCls) {
            snprintf(errBuf, errBufLen, "CGVirtualDisplay private classes unavailable on this macOS version");
            return NULL;
        }

        id desc = [[descCls alloc] init];
        NSString *displayName = (name && name[0] != '\0')
            ? [NSString stringWithUTF8String:name]
            : @"noglass Virtual Display";

        uint32_t physW = hidpi ? width * 2 : width;
        uint32_t physH = hidpi ? height * 2 : height;

        [desc setValue:displayName forKey:@"name"];
        [desc setValue:@(physW) forKey:@"maxPixelsWide"];
        [desc setValue:@(physH) forKey:@"maxPixelsHigh"];
        [(NGVirtualDisplayDescriptor *)desc setSizeInMillimeters:CGSizeMake(531.0, 299.0)];
        [(NGVirtualDisplayDescriptor *)desc setVendorID:0x4E47]; // "NG"
        [(NGVirtualDisplayDescriptor *)desc setProductID:0x0001];
        [(NGVirtualDisplayDescriptor *)desc setSerialNum:0x0001];
        [(NGVirtualDisplayDescriptor *)desc setQueue:dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0)];

        id display = [(NGVirtualDisplay *)[displayCls alloc] initWithDescriptor:desc];
        if (!display) {
            snprintf(errBuf, errBufLen, "CGVirtualDisplay initWithDescriptor returned nil (must run inside an active Aqua GUI user session)");
            return NULL;
        }

        CGFloat hz = refresh > 0 ? (CGFloat)refresh : 60.0;
        // For HiDPI, pass the native 2x pixel mode first (macOS exposes 1x logical Retina scaling automatically),
        // followed by the 1x mode as fallback.
        NSMutableArray *modes = [NSMutableArray array];
        if (hidpi) {
            id hiMode = [(NGVirtualDisplayMode *)[modeCls alloc] initWithWidth:physW height:physH refreshRate:hz];
            [modes addObject:hiMode];
        }
        id baseMode = [(NGVirtualDisplayMode *)[modeCls alloc] initWithWidth:width height:height refreshRate:hz];
        [modes addObject:baseMode];

        id settings = [[settingsCls alloc] init];
        [(NGVirtualDisplaySettings *)settings setHiDPI:(hidpi ? 1 : 0)];
        [(NGVirtualDisplaySettings *)settings setModes:modes];

        BOOL ok = [(NGVirtualDisplay *)display applySettings:settings];
        if (!ok) {
            snprintf(errBuf, errBufLen, "CGVirtualDisplay applySettings failed for %ux%u@%uHz", width, height, refresh);
            return NULL;
        }

        if (outDisplayID) {
            *outDisplayID = [(NGVirtualDisplay *)display displayID];
        }

        return (__bridge_retained void *)display;
    }
}

void ng_vdisplay_destroy(void* handle) {
    if (!handle) {
        return;
    }
    @autoreleasepool {
        id display = (__bridge_transfer id)handle;
        (void)display;
    }
}
